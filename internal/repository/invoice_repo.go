package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrOrderCancelled is returned when invoicing a cancelled order.
var ErrOrderCancelled = errors.New("order is cancelled")

type InvoiceRepository interface {
	// Create issues an invoice for an order in the workspace, copying the
	// order's total, with the next invoice number. ErrNotFound for an
	// unknown order; ErrOrderCancelled; ErrDuplicate if the order already
	// has an invoice.
	Create(ctx context.Context, workspaceID, orderID int, issue, due time.Time) (domain.Invoice, error)

	// List returns a workspace's most recent invoices (newest first) with
	// their order, items and customer.
	List(ctx context.Context, workspaceID, limit int) ([]domain.Invoice, error)

	// SetStatus moves an unpaid invoice to paid (paidOn required) or void.
	// ErrNotFound for an unknown invoice; ErrStatusChange if not unpaid.
	SetStatus(ctx context.Context, workspaceID, invoiceID int, status string, paidOn time.Time) error
}

type invoiceRepository struct {
	repos *Repositories
}

func NewInvoiceRepository(r *Repositories) InvoiceRepository {
	return &invoiceRepository{repos: r}
}

func (r *invoiceRepository) Create(ctx context.Context, workspaceID, orderID int, issue, due time.Time) (domain.Invoice, error) {
	tx, err := r.repos.DB.Begin(ctx)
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

	inv := domain.Invoice{WorkspaceID: workspaceID, OrderID: orderID, IssueDate: issue, DueDate: due, Status: domain.InvoiceStatusUnpaid}
	err = tx.QueryRow(ctx, `
		INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
		SELECT $1, (SELECT COALESCE(MAX(number), 0) + 1 FROM invoices WHERE workspace_id = $1),
		       o.id, $3, $4, o.total, 'unpaid'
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

	if err := tx.Commit(ctx); err != nil {
		return domain.Invoice{}, fmt.Errorf("commit: %w", err)
	}
	return inv, nil
}

func (r *invoiceRepository) List(ctx context.Context, workspaceID, limit int) ([]domain.Invoice, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT i.id, i.workspace_id, i.number, i.order_id, i.issue_date, i.due_date,
		       i.amount::float8, i.status, i.paid_on, i.created_at, i.updated_at,
		       o.number, o.order_date, o.notes, o.total::float8,
		       c.id, c.first_name, c.last_name, c.company, c.email, c.phone_number,
		       c.street_address, c.city, c.state, c.zip_code
		FROM invoices i
		JOIN orders o ON o.id = i.order_id
		JOIN customers c ON c.id = o.customer_id
		WHERE i.workspace_id = $1
		ORDER BY i.number DESC
		LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list invoices: %w", err)
	}
	var out []domain.Invoice
	byOrder := map[int]int{}
	orderIDs := []int{}
	for rows.Next() {
		var inv domain.Invoice
		var paidOn *time.Time
		c := &inv.Customer
		if err := rows.Scan(&inv.ID, &inv.WorkspaceID, &inv.Number, &inv.OrderID, &inv.IssueDate, &inv.DueDate,
			&inv.Amount, &inv.Status, &paidOn, &inv.CreatedAt, &inv.UpdatedAt,
			&inv.Order.Number, &inv.Order.OrderDate, &inv.Order.Notes, &inv.Order.Total,
			&c.ID, &c.FirstName, &c.LastName, &c.Company, &c.Email, &c.PhoneNumber,
			&c.Street, &c.City, &c.State, &c.ZipCode); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan invoice: %w", err)
		}
		if paidOn != nil {
			inv.PaidOn = *paidOn
		}
		inv.Order.ID = inv.OrderID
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
		SELECT order_id, product_id, sku, name, quantity, unit_price::float8, line_total::float8
		FROM order_items WHERE order_id = ANY($1) ORDER BY id`, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	defer items.Close()
	for items.Next() {
		var orderID int
		var it domain.OrderItem
		if err := items.Scan(&orderID, &it.ProductID, &it.SKU, &it.Name, &it.Quantity, &it.UnitPrice, &it.LineTotal); err != nil {
			return nil, fmt.Errorf("scan item: %w", err)
		}
		inv := &out[byOrder[orderID]]
		inv.Order.Items = append(inv.Order.Items, it)
	}
	return out, items.Err()
}

func (r *invoiceRepository) SetStatus(ctx context.Context, workspaceID, invoiceID int, status string, paidOn time.Time) error {
	var paid any
	if status == domain.InvoiceStatusPaid {
		paid = paidOn
	}
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE invoices SET status = $3, paid_on = $4, updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND status = 'unpaid'`,
		invoiceID, workspaceID, status, paid)
	if err != nil {
		return fmt.Errorf("set invoice status: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := r.repos.DB.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM invoices WHERE id = $1 AND workspace_id = $2)`,
		invoiceID, workspaceID).Scan(&exists); err != nil {
		return fmt.Errorf("find invoice: %w", err)
	}
	if !exists {
		return ErrNotFound
	}
	return ErrStatusChange
}
