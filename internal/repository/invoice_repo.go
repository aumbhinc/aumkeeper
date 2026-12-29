package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrOrderCancelled is returned when invoicing a cancelled order.
var ErrOrderCancelled = errors.New("order is cancelled")

var (
	// ErrOverpayment means a payment is more than the invoice's balance.
	ErrOverpayment = errors.New("payment is more than the balance")
	// ErrHasPayments means an invoice with payments cannot be voided.
	ErrHasPayments = errors.New("invoice has payments")
	// ErrPaymentPosted means a payment belongs to a counter sale whose
	// journal is already in the books, so it cannot be removed from the
	// invoice. Refund or void the sale instead (#780).
	ErrPaymentPosted = errors.New("payment is part of a posted sale")
	// ErrInvoiceSalePosted means an invoice belongs to a register sale,
	// whose own journal holds it, so its dates stay with the sale.
	ErrInvoiceSalePosted = errors.New("invoice is part of a posted sale")
	// ErrInvoiceBeforeOrder means an invoice would be dated before its
	// order.
	ErrInvoiceBeforeOrder = errors.New("invoice date is before the order's date")
	// ErrPaymentKey means a payment form key is malformed, or was already
	// used for a payment on a different invoice.
	ErrPaymentKey = errors.New("payment form key is malformed or already used")
	// ErrPaymentKeyChanged is an ErrPaymentKey: the key was used for a
	// payment on this invoice, but this submit differs from it (a form
	// brought back with Back and edited). Nothing is recorded.
	ErrPaymentKeyChanged = fmt.Errorf("%w: the payment differs from the one recorded with this key", ErrPaymentKey)
)

type InvoiceRepository interface {
	// Create issues an invoice for an order in the workspace, copying the
	// order's total, with the next invoice number. ErrNotFound for an
	// unknown order; ErrOrderCancelled; ErrDuplicate if the order already
	// has an invoice.
	Create(ctx context.Context, workspaceID, orderID int, issue, due time.Time) (domain.Invoice, error)

	// Locale returns the workspace's country and currency codes, for
	// printing its invoices.
	Locale(ctx context.Context, workspaceID int) (country, currency string, err error)

	// List returns a workspace's most recent invoices (newest first) with
	// their order, items and customer. Every unpaid invoice is listed
	// whatever its age, on top of the newest limit, so money owed never
	// drops off (#1485); include names invoices to list as well.
	List(ctx context.Context, workspaceID, limit int, include ...int) ([]domain.Invoice, error)

	// SetStatus moves an unpaid invoice to paid, recording a payment of
	// its remaining balance on paidOn (method "other"), or to void, which
	// needs it to have no payments (ErrHasPayments). ErrNotFound for an
	// unknown invoice; ErrStatusChange if not unpaid.
	SetStatus(ctx context.Context, workspaceID, invoiceID int, status string, paidOn time.Time) error

	// SetDates changes an unpaid invoice's issue and due dates, and moves
	// its entries in the books to the new issue date. ErrNotFound for an
	// unknown invoice; ErrStatusChange if not unpaid; ErrHasPayments once
	// money was received; ErrInvoiceSalePosted for a register sale's
	// invoice; ErrInvoiceBeforeOrder; accounting.ErrPeriodClosed when
	// either issue date is in a closed period.
	SetDates(ctx context.Context, workspaceID, invoiceID int, issue, due time.Time, actorID int) error

	// AddPayment records a payment on an unpaid invoice. When payments
	// reach the amount the invoice becomes paid on p.PaidOn. ErrNotFound,
	// ErrStatusChange if not unpaid, ErrOverpayment above the balance.
	AddPayment(ctx context.Context, workspaceID, invoiceID int, p domain.InvoicePayment, recordedBy int) (domain.Invoice, error)
	// DeletePayment removes a payment recorded by mistake; a paid invoice
	// becomes unpaid again. ErrNotFound for an unknown invoice or payment;
	// ErrStatusChange on a void invoice or a reversed sale;
	// ErrPaymentPosted when the invoice's order has a posted counter-sale
	// journal (refund or void the sale instead).
	DeletePayment(ctx context.Context, workspaceID, invoiceID, paymentID int) error
}

type invoiceRepository struct {
	repos *Repositories
}

func NewInvoiceRepository(r *Repositories) InvoiceRepository {
	return &invoiceRepository{repos: r}
}

func (r *invoiceRepository) Locale(ctx context.Context, workspaceID int) (country, currency string, err error) {
	err = r.repos.DB.QueryRow(ctx, `SELECT country, currency FROM workspaces WHERE id = $1`, workspaceID).Scan(&country, &currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("workspace currency: %w", err)
	}
	return country, currency, nil
}

func (r *invoiceRepository) Create(ctx context.Context, workspaceID, orderID int, issue, due time.Time) (domain.Invoice, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Invoice{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	// Serialise invoice numbering within the workspace.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID); err != nil {
		return domain.Invoice{}, fmt.Errorf("lock workspace: %w", err)
	}

	var status string
	if err := tx.QueryRow(ctx,
		`SELECT status FROM orders WHERE id = $1 AND workspace_id = $2 FOR UPDATE`,
		orderID, workspaceID).Scan(&status); errors.Is(err, pgx.ErrNoRows) {
		return domain.Invoice{}, ErrNotFound
	} else if err != nil {
		return domain.Invoice{}, fmt.Errorf("lock order: %w", err)
	}
	if status == domain.OrderStatusCancelled {
		return domain.Invoice{}, ErrOrderCancelled
	}

	inv, err := issueInvoiceTx(ctx, tx, workspaceID, orderID, issue, due, 0)
	if err != nil {
		return domain.Invoice{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Invoice{}, fmt.Errorf("commit: %w", err)
	}
	return inv, nil
}

// issueInvoiceTx inserts an unpaid invoice for the order's total with the
// next number and posts its issue journals, inside tx. The caller holds the
// workspace lock (numbering) and the order lock. ErrDuplicate if the order
// already has an invoice.
func issueInvoiceTx(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, issue, due time.Time, actorID int) (domain.Invoice, error) {
	inv := domain.Invoice{WorkspaceID: workspaceID, OrderID: orderID, IssueDate: issue, DueDate: due, Status: domain.InvoiceStatusUnpaid}
	err := tx.QueryRow(ctx, `
		INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status, seller_tax_number)
		SELECT $1, (SELECT COALESCE(MAX(number), 0) + 1 FROM invoices WHERE workspace_id = $1),
		       o.id, $3, $4, o.total, 'unpaid', (SELECT tax_number FROM workspaces WHERE id = $1)
		FROM orders o WHERE o.id = $2
		RETURNING id, number, amount::float8, created_at, updated_at`,
		workspaceID, orderID, issue, due,
	).Scan(&inv.ID, &inv.Number, &inv.Amount, &inv.CreatedAt, &inv.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Invoice{}, ErrDuplicate
		}
		return domain.Invoice{}, fmt.Errorf("insert invoice: %w", err)
	}
	if err := postInvoiceIssue(ctx, tx, workspaceID, inv.ID, actorID); err != nil {
		return domain.Invoice{}, err
	}
	return inv, nil
}

func (r *invoiceRepository) List(ctx context.Context, workspaceID, limit int, include ...int) ([]domain.Invoice, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT i.id, i.workspace_id, i.number, i.order_id, i.issue_date, i.due_date,
		       i.amount::float8, i.status, i.paid_on, i.created_at, i.updated_at, i.amount_paid::float8,
		       o.number, o.order_date, o.notes, o.subtotal::float8, o.discount::float8, o.tax_rate::float8, o.tax::float8, o.total::float8,
		       c.id, c.first_name, c.last_name, c.company, c.email, c.phone_number,
		       c.street_address, c.city, c.state, c.zip_code, w.currency, w.country,
		       COALESCE(o.tax_name, w.tax_name), COALESCE(i.seller_tax_number, w.tax_number), o.tax_inclusive, o.tax_removed::float8
		FROM invoices i
		JOIN workspaces w ON w.id = i.workspace_id
		JOIN orders o ON o.id = i.order_id
		JOIN customers c ON c.id = o.customer_id
		WHERE i.workspace_id = $1
		  AND (i.status = 'unpaid' OR i.id = ANY($3)
		       OR i.id IN (SELECT id FROM invoices WHERE workspace_id = $1 ORDER BY number DESC LIMIT $2))
		ORDER BY i.number DESC`, workspaceID, limit, include)
	if err != nil {
		return nil, fmt.Errorf("list invoices: %w", err)
	}
	var out []domain.Invoice
	byOrder := map[int]int{}
	orderIDs := []int{}
	for rows.Next() {
		var inv domain.Invoice
		var paidOn *time.Time
		var country, taxName, taxNumber string
		c := &inv.Customer
		if err := rows.Scan(&inv.ID, &inv.WorkspaceID, &inv.Number, &inv.OrderID, &inv.IssueDate, &inv.DueDate,
			&inv.Amount, &inv.Status, &paidOn, &inv.CreatedAt, &inv.UpdatedAt, &inv.AmountPaid,
			&inv.Order.Number, &inv.Order.OrderDate, &inv.Order.Notes, &inv.Order.Subtotal, &inv.Order.Discount, &inv.Order.TaxRate, &inv.Order.Tax, &inv.Order.Total,
			&c.ID, &c.FirstName, &c.LastName, &c.Company, &c.Email, &c.PhoneNumber,
			&c.Street, &c.City, &c.State, &c.ZipCode, &inv.Currency, &country, &taxName, &taxNumber, &inv.Order.TaxInclusive, &inv.Order.TaxRemoved); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan invoice: %w", err)
		}
		if paidOn != nil {
			inv.PaidOn = *paidOn
		}
		inv.Order.ID = inv.OrderID
		inv.Tax = currency.TaxFor(country, taxName, taxNumber)
		inv.Order.TaxName = inv.Tax.Label()
		byOrder[inv.OrderID] = len(out)
		orderIDs = append(orderIDs, inv.OrderID)
		out = append(out, inv)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list invoices: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}

	items, err := r.repos.DB.Query(ctx, `
		SELECT order_id, product_id, sku, name, quantity, unit_price::float8, discount::float8, line_total::float8, `+soldColumns+`
		FROM order_items oi WHERE order_id = ANY($1) ORDER BY id`, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	for items.Next() {
		var orderID int
		var it domain.OrderItem
		if err := items.Scan(append([]any{&orderID, &it.ProductID, &it.SKU, &it.Name, &it.Quantity, &it.UnitPrice, &it.Discount, &it.LineTotal},
			soldDest(&it.Sold)...)...); err != nil {
			items.Close()
			return nil, fmt.Errorf("scan item: %w", err)
		}
		inv := &out[byOrder[orderID]]
		inv.Order.Items = append(inv.Order.Items, it)
	}
	items.Close()
	if err := items.Err(); err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}

	byID := map[int]int{}
	ids := make([]int, len(out))
	for i, inv := range out {
		byID[inv.ID] = i
		ids[i] = inv.ID
	}
	pays, err := r.repos.DB.Query(ctx, `
		SELECT id, invoice_id, paid_on, amount::float8, method, reference, note, recorded_by_email, created_at
		FROM invoice_payments WHERE workspace_id = $1 AND invoice_id = ANY($2)
		ORDER BY paid_on, id`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("list payments: %w", err)
	}
	defer pays.Close()
	for pays.Next() {
		var p domain.InvoicePayment
		if err := pays.Scan(&p.ID, &p.InvoiceID, &p.PaidOn, &p.Amount, &p.Method, &p.Reference, &p.Note, &p.RecordedBy, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan payment: %w", err)
		}
		inv := &out[byID[p.InvoiceID]]
		inv.Payments = append(inv.Payments, p)
	}
	return out, pays.Err()
}

// lockInvoice locks an invoice row in tx and returns its status, amount
// and amount paid. ErrNotFound if it is not in the workspace.
func lockInvoice(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int) (status string, amount, paid float64, err error) {
	err = tx.QueryRow(ctx, `
		SELECT status, amount::float8, amount_paid::float8 FROM invoices
		WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, invoiceID, workspaceID).Scan(&status, &amount, &paid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, 0, ErrNotFound
	}
	if err != nil {
		return "", 0, 0, fmt.Errorf("lock invoice: %w", err)
	}
	return status, amount, paid, nil
}

// cents rounds money to whole cents.
func cents(v float64) int64 { return int64(math.Round(v * 100)) }

// insertPayment adds a payment and updates the invoice's total paid and
// status, inside tx. balance is what was owed before it.
func insertPayment(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, p domain.InvoicePayment, recordedBy int, email string) (int, error) {
	if err := checkDrawerDay(ctx, tx, workspaceID, p.PaidOn); err != nil {
		return 0, err
	}
	var id int
	if err := tx.QueryRow(ctx, `
		INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method, reference, note, recorded_by, recorded_by_email, request_key)
		VALUES ($1, $2, $3, round($4::numeric, 2), $5, $6, $7, $8, $9, $10) RETURNING id`,
		workspaceID, invoiceID, p.PaidOn, p.Amount, p.Method, p.Reference, p.Note, nullIfZero(recordedBy), email, p.RequestKey).Scan(&id); err != nil {
		return 0, fmt.Errorf("insert payment: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE invoices
		SET amount_paid = amount_paid + round($3::numeric, 2),
		    status = CASE WHEN amount_paid + round($3::numeric, 2) >= amount THEN 'paid' ELSE status END,
		    paid_on = CASE WHEN amount_paid + round($3::numeric, 2) >= amount THEN $4::date ELSE paid_on END,
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID, p.Amount, p.PaidOn); err != nil {
		return 0, fmt.Errorf("update invoice paid: %w", err)
	}
	return id, nil
}

// invoiceNumber reads an invoice's number in tx, for journal descriptions.
func invoiceNumber(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int) (int, error) {
	var n int
	if err := tx.QueryRow(ctx, `SELECT number FROM invoices WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID).Scan(&n); err != nil {
		return 0, fmt.Errorf("read invoice number: %w", err)
	}
	return n, nil
}

// recordAndPostPayment inserts a payment and posts its journal, in tx.
func recordAndPostPayment(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, p domain.InvoicePayment, recordedBy int, email string) error {
	// An invoice issued before issue journals existed gets its owed
	// balance opened now, so the payment cannot take receivables negative.
	if err := ensureInvoiceOpening(ctx, tx, workspaceID, invoiceID, p.PaidOn, recordedBy); err != nil {
		return err
	}
	id, err := insertPayment(ctx, tx, workspaceID, invoiceID, p, recordedBy, email)
	if err != nil {
		return err
	}
	number, err := invoiceNumber(ctx, tx, workspaceID, invoiceID)
	if err != nil {
		return err
	}
	// Post the stored amount (rounded to cents by the database), so a
	// sub-cent input cannot split the journal from the payment row.
	var stored int64
	if err := tx.QueryRow(ctx, `SELECT round(amount * 100)::bigint FROM invoice_payments WHERE id = $1 AND workspace_id = $2`, id, workspaceID).Scan(&stored); err != nil {
		return fmt.Errorf("read stored payment: %w", err)
	}
	return postInvoicePayment(ctx, tx, workspaceID, invoiceID, id, number, p.PaidOn, p.Method, stored, recordedBy)
}

func (r *invoiceRepository) SetStatus(ctx context.Context, workspaceID, invoiceID int, status string, paidOn time.Time) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
	cur, amount, paid, err := lockInvoice(ctx, tx, workspaceID, invoiceID)
	if err != nil {
		return err
	}
	if cur != domain.InvoiceStatusUnpaid {
		return ErrStatusChange
	}
	switch status {
	case domain.InvoiceStatusPaid:
		if bal := cents(amount) - cents(paid); bal > 0 {
			if err := recordAndPostPayment(ctx, tx, workspaceID, invoiceID, domain.InvoicePayment{
				PaidOn: paidOn, Amount: float64(bal) / 100, Method: domain.PayOther,
			}, 0, ""); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `
			UPDATE invoices SET status = 'paid', paid_on = $3, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID, paidOn); err != nil {
			return fmt.Errorf("set invoice paid: %w", err)
		}
	case domain.InvoiceStatusVoid:
		if cents(paid) > 0 {
			return ErrHasPayments
		}
		if err := reverseInvoiceIssued(ctx, tx, workspaceID, invoiceID, paidOn, 0); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE invoices SET status = 'void', paid_on = NULL, updated_at = NOW()
			WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID); err != nil {
			return fmt.Errorf("void invoice: %w", err)
		}
	default:
		return ErrStatusChange
	}
	return tx.Commit(ctx)
}

func (r *invoiceRepository) AddPayment(ctx context.Context, workspaceID, invoiceID int, p domain.InvoicePayment, recordedBy int) (domain.Invoice, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Invoice{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
		return domain.Invoice{}, err
	}
	status, amount, paid, err := lockInvoice(ctx, tx, workspaceID, invoiceID)
	if err != nil {
		return domain.Invoice{}, err
	}
	// With the workspace and invoice locked, an earlier payment with this
	// key is visible. A repeat returns that payment's result (the invoice
	// as it stands), before the status and balance checks: the first
	// submit may have paid the invoice in full.
	if p.RequestKey != "" {
		if len(p.RequestKey) > 64 {
			return domain.Invoice{}, ErrPaymentKey
		}
		var (
			prior          int
			priorCents     int64
			priorOn        time.Time
			method, ref, n string
		)
		err := tx.QueryRow(ctx, `SELECT invoice_id, round(amount * 100)::bigint, paid_on, method, reference, note
			FROM invoice_payments WHERE workspace_id = $1 AND request_key = $2`,
			workspaceID, p.RequestKey).Scan(&prior, &priorCents, &priorOn, &method, &ref, &n)
		switch {
		case err == nil && prior != invoiceID:
			return domain.Invoice{}, ErrPaymentKey
		case err == nil:
			// Only an exact repeat is a repeat. Anything else was not
			// recorded, and saying "done" would be false.
			if priorCents != int64(math.Round(p.Amount*100)) || method != p.Method || ref != p.Reference || n != p.Note ||
				priorOn.Format("2006-01-02") != p.PaidOn.Format("2006-01-02") {
				return domain.Invoice{}, ErrPaymentKeyChanged
			}
			return readInvoicePaid(ctx, tx, workspaceID, invoiceID, amount)
		case !errors.Is(err, pgx.ErrNoRows):
			return domain.Invoice{}, fmt.Errorf("read payment key: %w", err)
		}
	}
	if status != domain.InvoiceStatusUnpaid {
		return domain.Invoice{}, ErrStatusChange
	}
	if cents(p.Amount) <= 0 || cents(p.Amount) > cents(amount)-cents(paid) {
		return domain.Invoice{}, ErrOverpayment
	}
	if err := recordAndPostPayment(ctx, tx, workspaceID, invoiceID, p, recordedBy, p.RecordedBy); err != nil {
		return domain.Invoice{}, err
	}
	inv, err := readInvoicePaid(ctx, tx, workspaceID, invoiceID, amount)
	if err != nil {
		return domain.Invoice{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Invoice{}, fmt.Errorf("commit: %w", err)
	}
	return inv, nil
}

// readInvoicePaid reads an invoice's status and paid total in tx.
func readInvoicePaid(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, amount float64) (domain.Invoice, error) {
	inv := domain.Invoice{ID: invoiceID, WorkspaceID: workspaceID, Amount: amount}
	var paidOn *time.Time
	if err := tx.QueryRow(ctx, `SELECT status, amount_paid::float8, paid_on FROM invoices WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID).
		Scan(&inv.Status, &inv.AmountPaid, &paidOn); err != nil {
		return domain.Invoice{}, fmt.Errorf("read invoice: %w", err)
	}
	if paidOn != nil {
		inv.PaidOn = *paidOn
	}
	return inv, nil
}

func (r *invoiceRepository) DeletePayment(ctx context.Context, workspaceID, invoiceID, paymentID int) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
		return err
	}
	status, _, _, err := lockInvoice(ctx, tx, workspaceID, invoiceID)
	if err != nil {
		return err
	}
	if status == domain.InvoiceStatusVoid {
		return ErrStatusChange
	}
	var reversed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM sale_reversals r JOIN invoices i ON i.order_id = r.order_id
		WHERE i.workspace_id = $1 AND i.id = $2)`, workspaceID, invoiceID).Scan(&reversed); err != nil {
		return err
	}
	if reversed {
		return ErrStatusChange
	}
	var paidOn time.Time
	var method string
	err = tx.QueryRow(ctx, `
		SELECT paid_on, method FROM invoice_payments WHERE id = $1 AND invoice_id = $2 AND workspace_id = $3`,
		paymentID, invoiceID, workspaceID).Scan(&paidOn, &method)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := checkDrawerDay(ctx, tx, workspaceID, paidOn); err != nil {
		return err
	}
	// A counter sale's journal holds this payment as cash and revenue.
	// Deleting the payment would leave the books and the invoice apart.
	var posted bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM invoices i
		JOIN accounting_journals j ON j.workspace_id = i.workspace_id AND j.source_key = 'pos-sale:' || i.order_id::text
		WHERE i.workspace_id = $1 AND i.id = $2 AND i.order_id IS NOT NULL AND j.posted)`,
		workspaceID, invoiceID).Scan(&posted); err != nil {
		return fmt.Errorf("check sale journal: %w", err)
	}
	if posted {
		return ErrPaymentPosted
	}
	var amount float64
	err = tx.QueryRow(ctx, `
		DELETE FROM invoice_payments WHERE id = $1 AND invoice_id = $2 AND workspace_id = $3
		RETURNING amount::float8`, paymentID, invoiceID, workspaceID).Scan(&amount)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete payment: %w", err)
	}
	if err := reverseInvoicePayment(ctx, tx, workspaceID, invoiceID, paymentID, paidOn, method, cents(amount)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE invoices
		SET amount_paid = GREATEST(amount_paid - round($3::numeric, 2), 0),
		    status = CASE WHEN amount_paid - round($3::numeric, 2) < amount THEN 'unpaid' ELSE status END,
		    paid_on = CASE WHEN amount_paid - round($3::numeric, 2) < amount THEN NULL ELSE paid_on END,
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2`, invoiceID, workspaceID, amount); err != nil {
		return fmt.Errorf("update invoice paid: %w", err)
	}
	return tx.Commit(ctx)
}
