package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ImportedOrders stores drafts and past orders brought in from another
// system (#1756). Every call is scoped to one workspace. Only Confirm places
// an order; nothing else here touches stock, orders or the books.
type ImportedOrders struct{ repos *Repositories }

func NewImportedOrders(r *Repositories) *ImportedOrders { return &ImportedOrders{repos: r} }

// ErrImportedClosed means the order was confirmed or discarded already.
var ErrImportedClosed = errors.New("imported order closed")

// ErrImportedIncomplete means a draft can't become an order yet: a customer
// or product isn't chosen, or its amounts can't be carried over.
var ErrImportedIncomplete = errors.New("imported order incomplete")

// Known returns which of keys are imported already, with the ID of each.
func (r *ImportedOrders) Known(ctx context.Context, workspaceID int, source string, keys []string) (map[string]int, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT number_key, id FROM imported_orders
		WHERE workspace_id = $1 AND source = $2 AND number_key = ANY($3::text[]) AND state <> 'discarded'`, workspaceID, source, keys)
	if err != nil {
		return nil, fmt.Errorf("known imported orders: %w", err)
	}
	out := map[string]int{}
	var k string
	var id int
	if _, err := pgx.ForEachRow(rows, []any{&k, &id}, func() error {
		out[k] = id
		return nil
	}); err != nil {
		return nil, fmt.Errorf("known imported orders: %w", err)
	}
	return out, nil
}

// NewImportedOrder is one order to save. NewCustomer is the index of the
// customer to add for it, or -1 to use the order's CustomerID.
type NewImportedOrder struct {
	domain.ImportedOrder
	NewCustomer int
}

// Add saves the customers and the orders, all or none. An order that is
// there already is left alone, and so is a customer: it is used, not added
// again. It says how many of each were added.
func (r *ImportedOrders) Add(ctx context.Context, workspaceID int, customers []domain.Customer, orders []NewImportedOrder, by domain.User) (addedOrders, addedCustomers int, err error) {
	if len(orders) == 0 {
		return 0, 0, nil
	}
	tx, err := (&ListImportRepository{repos: r.repos}).begin(ctx, workspaceID)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)

	ids := make([]int, len(customers))
	for i, c := range customers {
		added := false
		if ids[i], added, err = findOrAddCustomer(ctx, tx, workspaceID, c); err != nil {
			return 0, 0, err
		}
		if added {
			addedCustomers++
		}
	}

	for _, o := range orders {
		if o.NewCustomer >= 0 {
			o.CustomerID = ids[o.NewCustomer]
		}
		original, err := json.Marshal(o.Original)
		if err != nil {
			return 0, 0, fmt.Errorf("original of imported order: %w", err)
		}
		var id int
		err = tx.QueryRow(ctx, `
			INSERT INTO imported_orders (workspace_id, kind, source, number, number_key, order_date, source_status, invoice_sent,
			                             payment_status, fulfillment_status, customer_id, customer_name, customer_company, customer_email,
			                             customer_phone, notes, discount_cents, shipping_cents, tax_cents, tax_inclusive, total_cents,
			                             original, imported_by)
			VALUES ($1, $2, $3, $4, $5, $6::date, $7, $8, $9, $10,
			        (SELECT c.id FROM customers c WHERE c.workspace_id = $1 AND c.id = $11),
			        $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
			ON CONFLICT (workspace_id, source, number_key) WHERE state <> 'discarded' DO NOTHING
			RETURNING id`,
			workspaceID, o.Kind, o.Source, o.Number, o.NumberKey, o.Date, o.SourceStatus, o.InvoiceSent,
			o.PaymentStatus, o.FulfillmentStatus, o.CustomerID, o.Name, o.Company, o.Email,
			o.Phone, o.Notes, o.Discount, o.Shipping, o.Tax, o.TaxInclusive, o.Total,
			original, nullIfZero(by.ID)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, 0, fmt.Errorf("import order %s: %w", o.Number, err)
		}
		if err := insertImportedLines(ctx, tx, workspaceID, id, o.Lines); err != nil {
			return 0, 0, err
		}
		addedOrders++
	}
	if addedOrders == 0 {
		return 0, 0, nil // every order was there already: no customer is added either
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit: %w", err)
	}
	return addedOrders, addedCustomers, nil
}

// findOrAddCustomer is the customer c, added when there is none with the same
// email, or the same name and business and no contact detail that differs.
// The caller holds the list import lock, so two imports or edits at the same
// moment add one customer.
func findOrAddCustomer(ctx context.Context, tx pgx.Tx, workspaceID int, c domain.Customer) (id int, added bool, err error) {
	err = tx.QueryRow(ctx, `
		SELECT id FROM customers
		WHERE workspace_id = $1 AND NOT is_walk_in
		  AND (($5::text <> '' AND lower(email) = lower($5::text))
		    OR (lower(COALESCE(NULLIF(TRIM(first_name || ' ' || last_name), ''), company)) =
		        lower(COALESCE(NULLIF(TRIM($2::text || ' ' || $3::text), ''), $4::text))
		      AND lower(company) = lower($4::text)
		      AND (phone_number = '' OR $6::text = '' OR phone_number = $6::text)
		      AND (email = '' OR $5::text = '' OR lower(email) = lower($5::text))))
		ORDER BY ($5::text <> '' AND lower(email) = lower($5::text)) DESC, id LIMIT 1`,
		workspaceID, c.FirstName, c.LastName, c.Company, c.Email, c.PhoneNumber).Scan(&id)
	if err == nil {
		return id, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("find imported customer: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO customers (workspace_id, first_name, last_name, company, email, phone_number,
		                       street_address, city, state, zip_code, notes, status, price_level)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
		workspaceID, c.FirstName, c.LastName, c.Company, c.Email, c.PhoneNumber,
		c.Street, c.City, c.State, c.ZipCode, c.Notes, domain.CustomerActive, domain.PriceLevelRetail).Scan(&id); err != nil {
		return 0, false, fmt.Errorf("add imported customer: %w", err)
	}
	return id, true, nil
}

// insertImportedLines adds an order's lines. A product of another business
// is saved as not chosen.
func insertImportedLines(ctx context.Context, tx pgx.Tx, workspaceID, id int, lines []domain.ImportedLine) error {
	b := &pgx.Batch{}
	for i, l := range lines {
		b.Queue(`INSERT INTO imported_order_lines (workspace_id, imported_order_id, position, product_id, name, sku, barcode, quantity, unit_price_cents, discount_cents, not_taxable)
			VALUES ($1, $2, $3, (SELECT p.id FROM products p WHERE p.workspace_id = $1 AND p.id = $4), $5, $6, $7, $8, $9, $10, $11)`,
			workspaceID, id, i, l.ProductID, l.Name, l.SKU, l.Barcode, l.Quantity, l.Unit, l.Discount, l.NotTaxable)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("lines of imported order: %w", err)
	}
	return nil
}

const importedColumns = `i.id, i.workspace_id, i.kind, i.state, i.source, i.number, i.number_key, i.order_date, i.source_status, i.invoice_sent,
	i.payment_status, i.fulfillment_status, COALESCE(i.customer_id, 0),
	COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company, ''),
	i.customer_name, i.customer_company, i.customer_email, i.customer_phone, i.notes,
	i.discount_cents, i.shipping_cents, i.tax_cents, i.tax_inclusive, i.total_cents, i.version,
	COALESCE(i.order_id, 0), COALESCE(o.number, 0), i.created_at, i.closed_at`

const importedFrom = ` FROM imported_orders i
	LEFT JOIN customers c ON c.id = i.customer_id AND c.workspace_id = i.workspace_id
	LEFT JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id`

func importedDest(o *domain.ImportedOrder) []any {
	return []any{&o.ID, &o.WorkspaceID, &o.Kind, &o.State, &o.Source, &o.Number, &o.NumberKey, &o.Date, &o.SourceStatus, &o.InvoiceSent,
		&o.PaymentStatus, &o.FulfillmentStatus, &o.CustomerID, &o.Customer,
		&o.Name, &o.Company, &o.Email, &o.Phone, &o.Notes,
		&o.Discount, &o.Shipping, &o.Tax, &o.TaxInclusive, &o.Total, &o.Version,
		&o.OrderID, &o.OrderNumber, &o.CreatedAt, &o.ClosedAt}
}

// List returns the imported orders of one kind that were not discarded,
// newest first, drafts still to confirm before confirmed ones. more is
// whether there are others below the limit.
func (r *ImportedOrders) List(ctx context.Context, workspaceID int, kind string, limit, offset int) (out []domain.ImportedOrder, more bool, err error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT `+importedColumns+`, l.n, l.units, l.unmatched`+importedFrom+`
		CROSS JOIN LATERAL (SELECT count(*)::int AS n, COALESCE(sum(quantity), 0)::int AS units, count(*) FILTER (WHERE product_id IS NULL)::int AS unmatched
			FROM imported_order_lines WHERE imported_order_id = i.id) l
		WHERE i.workspace_id = $1 AND i.kind = $2 AND i.state <> 'discarded'
		ORDER BY (i.state = 'confirmed'), i.order_date DESC, i.id DESC LIMIT $3 OFFSET $4`, workspaceID, kind, limit+1, offset)
	if err != nil {
		return nil, false, fmt.Errorf("list imported orders: %w", err)
	}
	out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.ImportedOrder, error) {
		var o domain.ImportedOrder
		err := row.Scan(append(importedDest(&o), &o.LineCount, &o.Units, &o.Unmatched)...)
		return o, err
	})
	if err != nil {
		return nil, false, fmt.Errorf("list imported orders: %w", err)
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// Get returns one imported order with its lines, or ErrNotFound.
func (r *ImportedOrders) Get(ctx context.Context, workspaceID, id int) (domain.ImportedOrder, error) {
	return getImported(ctx, r.repos.DB, workspaceID, id, "")
}

func getImported(ctx context.Context, q db, workspaceID, id int, lock string) (domain.ImportedOrder, error) {
	var o domain.ImportedOrder
	var original []byte
	err := q.QueryRow(ctx, `SELECT `+importedColumns+`, i.original`+importedFrom+` WHERE i.workspace_id = $1 AND i.id = $2 `+lock, workspaceID, id).
		Scan(append(importedDest(&o), &original)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrNotFound
	}
	if err != nil {
		return o, fmt.Errorf("get imported order: %w", err)
	}
	if err := json.Unmarshal(original, &o.Original); err != nil {
		return o, fmt.Errorf("original of imported order %d: %w", id, err)
	}
	rows, err := q.Query(ctx, `
		SELECT COALESCE(l.product_id, 0), COALESCE(p.name, ''), COALESCE(p.stock_quantity, 0), p.id IS NOT NULL AND `+neverCounted("$1")+`, l.name, l.sku, l.barcode, l.quantity, l.unit_price_cents, l.discount_cents, l.not_taxable
		FROM imported_order_lines l LEFT JOIN products p ON p.id = l.product_id AND p.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND l.imported_order_id = $2 ORDER BY l.position`, workspaceID, id)
	if err != nil {
		return o, fmt.Errorf("lines of imported order: %w", err)
	}
	o.Lines, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.ImportedLine, error) {
		var l domain.ImportedLine
		err := row.Scan(&l.ProductID, &l.Product, &l.Stock, &l.NotCounted, &l.Name, &l.SKU, &l.Barcode, &l.Quantity, &l.Unit, &l.Discount, &l.NotTaxable)
		if l.ProductID == 0 {
			o.Unmatched++
		}
		o.Units += l.Quantity
		return l, err
	})
	if err != nil {
		return o, fmt.Errorf("lines of imported order: %w", err)
	}
	o.LineCount = len(o.Lines)
	return o, nil
}

// open locks a draft or past order that can still change. The workspace is
// locked first, in the order sales and merges take their locks.
// adding also takes the list import lock, before the others as imports do, for
// a change that may add a customer.
func (r *ImportedOrders) open(ctx context.Context, workspaceID, id, version int, adding bool) (pgx.Tx, domain.ImportedOrder, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return nil, domain.ImportedOrder{}, fmt.Errorf("begin: %w", err)
	}
	o, err := func() (o domain.ImportedOrder, err error) {
		if adding {
			if err := lockListImport(ctx, tx, workspaceID); err != nil {
				return o, err
			}
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID); err != nil {
			return o, fmt.Errorf("lock workspace: %w", err)
		}
		if o, err = getImported(ctx, tx, workspaceID, id, "FOR UPDATE OF i"); err != nil {
			return o, err
		}
		if o.State != domain.ImportedKept {
			return o, ErrImportedClosed
		}
		if o.Version != version {
			return o, ErrEditConflict
		}
		return o, nil
	}()
	if err != nil {
		tx.Rollback(ctx)
		return nil, o, err
	}
	return tx, o, nil
}

// Save replaces what the owner can change: the customer, date, notes,
// amounts and lines. The original stays as imported. add is a customer to
// find or add for it, in the same transaction; the other orders still without
// a customer that name the same one get them too.
func (r *ImportedOrders) Save(ctx context.Context, o domain.ImportedOrder, add *domain.Customer) error {
	tx, _, err := r.open(ctx, o.WorkspaceID, o.ID, o.Version, add != nil)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if add != nil {
		if o.CustomerID, _, err = findOrAddCustomer(ctx, tx, o.WorkspaceID, *add); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE imported_orders i SET customer_id = $3, version = i.version + 1, updated_at = NOW() FROM imported_orders this
			WHERE this.workspace_id = $1 AND this.id = $2 AND i.workspace_id = $1 AND i.id <> $2 AND i.customer_id IS NULL AND i.state = 'imported'
			  AND lower(i.customer_name) = lower(this.customer_name) AND lower(i.customer_company) = lower(this.customer_company)
			  AND i.customer_email = this.customer_email AND i.customer_phone = this.customer_phone`,
			o.WorkspaceID, o.ID, o.CustomerID); err != nil {
			return fmt.Errorf("customer of imported orders: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE imported_orders SET order_date = $3::date, notes = $4, discount_cents = $5, shipping_cents = $6, tax_cents = $7, total_cents = $8,
		       customer_id = (SELECT c.id FROM customers c WHERE c.workspace_id = $1 AND c.id = $9 AND NOT c.is_walk_in),
		       version = version + 1, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2`,
		o.WorkspaceID, o.ID, o.Date, o.Notes, o.Discount, o.Shipping, o.Tax, o.Total, o.CustomerID); err != nil {
		return fmt.Errorf("save imported order: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM imported_order_lines WHERE workspace_id = $1 AND imported_order_id = $2`, o.WorkspaceID, o.ID); err != nil {
		return fmt.Errorf("save imported order: %w", err)
	}
	if err := insertImportedLines(ctx, tx, o.WorkspaceID, o.ID, o.Lines); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// Discard takes an imported order off the lists. Its number can then be
// imported again.
func (r *ImportedOrders) Discard(ctx context.Context, workspaceID, id, version int, by domain.User) error {
	tx, _, err := r.open(ctx, workspaceID, id, version, false)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE imported_orders SET state = 'discarded', closed_by = $3, closed_at = NOW(), version = version + 1, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2`, workspaceID, id, nullIfZero(by.ID)); err != nil {
		return fmt.Errorf("discard imported order: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// Confirm turns a draft into an open order dated day, to be paid later, at
// the draft's own prices, discount, tax and total. This is where stock is
// taken out, exactly as New order does it. A draft becomes one order at most:
// confirming it again returns ErrImportedClosed.
func (r *ImportedOrders) Confirm(ctx context.Context, workspaceID, id, version int, day time.Time, note string, by domain.User) (domain.Order, error) {
	tx, d, err := r.open(ctx, workspaceID, id, version, false)
	if err != nil {
		return domain.Order{}, err
	}
	defer tx.Rollback(ctx)
	if d.Kind != domain.ImportedDraft || d.CustomerID == 0 || d.Unmatched > 0 || len(d.Lines) == 0 || d.Shipping != 0 || d.Sum() != d.Total {
		return domain.Order{}, ErrImportedIncomplete
	}
	o := domain.Order{WorkspaceID: workspaceID, CustomerID: d.CustomerID, OrderDate: day, Status: domain.OrderStatusOpen, Notes: note,
		ClientToken: fmt.Sprintf("imported-%d", d.ID), CreatedBy: by,
		Fixed: &domain.FixedSale{Discount: d.Discount, Tax: d.Tax, Total: d.Total, TaxInclusive: d.TaxInclusive, Source: "Shopify " + d.Number}}
	// Nobody has said how many there are of a product just added from the
	// file. That these were there to sell is known, so that is recorded first;
	// a product somebody counted is never topped up.
	uncounted := map[int]int{}
	for _, l := range d.Lines {
		if l.NotCounted {
			uncounted[l.ProductID] += l.Quantity
		}
	}
	for _, p := range slices.Sorted(maps.Keys(uncounted)) {
		if _, err := moveStock(ctx, tx, workspaceID, p, uncounted[p], domain.StockOpening, "Starting stock for Shopify "+d.Number, 0, by); err != nil {
			return domain.Order{}, err
		}
	}
	for _, l := range d.Lines {
		o.Items = append(o.Items, domain.OrderItem{ProductID: l.ProductID, Quantity: l.Quantity})
		o.Fixed.Lines = append(o.Fixed.Lines, domain.FixedLine{Unit: l.Unit, Discount: l.Discount, Exempt: l.NotTaxable})
	}
	if o, err = createOrder(ctx, tx, o); err != nil {
		return domain.Order{}, err
	}
	if domain.Cents(o.Total) != d.Total || domain.Cents(o.Tax) != d.Tax {
		return domain.Order{}, fmt.Errorf("imported order %d: placed at %.2f with tax %.2f, not %d and %d cents", d.ID, o.Total, o.Tax, d.Total, d.Tax)
	}
	if _, err := tx.Exec(ctx, `UPDATE imported_orders SET state = 'confirmed', order_id = $3, closed_by = $4, closed_at = NOW(), version = version + 1, updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2`, workspaceID, id, o.ID, nullIfZero(by.ID)); err != nil {
		return domain.Order{}, fmt.Errorf("confirm imported order: %w", err)
	}
	// Checked last, as in Create.
	if err := accounting.CheckPeriod(ctx, tx, int64(workspaceID), o.OrderDate); err != nil {
		return domain.Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}
