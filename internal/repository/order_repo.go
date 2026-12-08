package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrInsufficientStock is returned by OrderRepository.Create when a product
// does not have enough stock. Product is the product's name; Available is
// what is left.
type ErrInsufficientStock struct {
	Product   string
	Available int
}

func (e *ErrInsufficientStock) Error() string {
	return fmt.Sprintf("only %d of %s in stock", e.Available, e.Product)
}

// ErrStatusChange is returned when an order's or invoice's status cannot
// change, e.g. because it is already final.
var ErrStatusChange = errors.New("status cannot change")

// ErrOrderInvoiced is returned when cancelling an order that has an
// invoice that is not void.
var ErrOrderInvoiced = errors.New("order has an invoice")

// ErrAlreadyPlaced is returned by Create and CreateSale when an order with
// the same client token was already placed: the form was submitted twice.
// ID is that order.
type ErrAlreadyPlaced struct{ ID int }

func (e *ErrAlreadyPlaced) Error() string { return fmt.Sprintf("order %d was already placed", e.ID) }

// ErrPaymentTotal is returned by CreateSale when the payments do not add up
// to the order's total (for example because a price changed). Total is the
// order's total as priced now.
type ErrPaymentTotal struct{ Total float64 }

func (e *ErrPaymentTotal) Error() string { return fmt.Sprintf("payments must add up to %.2f", e.Total) }

type OrderRepository interface {
	// Create stores the order and its items and takes the quantities out
	// of stock, all in one transaction. It assigns the next order number,
	// prices the order (catalog prices, the items' and order's discounts,
	// and the workspace's sales tax unless o.TaxExempt) and, when
	// o.WalkIn, sells to the workspace's walk-in customer (created on
	// first use). ErrNotFound if the customer or a product is not in the
	// workspace (or the product is inactive); *ErrInsufficientStock if
	// stock is short; *domain.PriceError for a discount that is too big;
	// *ErrAlreadyPlaced for a repeated client token.
	Create(ctx context.Context, o domain.Order) (domain.Order, error)

	// CreateSale places the order as Create does and, in the same
	// transaction, issues its invoice (dated issue, due the same day),
	// records the payments, which must add up to the total exactly
	// (*ErrPaymentTotal), and marks the order fulfilled. Nothing is saved
	// unless all of it is.
	CreateSale(ctx context.Context, o domain.Order, payments []domain.InvoicePayment, recordedBy int, issue time.Time) (domain.Order, error)

	// Get returns one of the workspace's orders with its items, customer
	// name, invoice and payments. ErrNotFound for an unknown order.
	Get(ctx context.Context, workspaceID, orderID int) (domain.Order, error)

	// List returns a workspace's most recent orders (newest first), with
	// customer names and items.
	List(ctx context.Context, workspaceID, limit int) ([]domain.Order, error)

	// SetStatus moves an open order to fulfilled or cancelled. Cancelling
	// puts its quantities back into stock. ErrNotFound for an unknown
	// order; ErrStatusChange if the order is not open; ErrOrderInvoiced
	// when cancelling an order whose invoice is not void.
	SetStatus(ctx context.Context, workspaceID, orderID int, status string) error

	// PlacedWith returns the order placed with a client token, or 0.
	PlacedWith(ctx context.Context, workspaceID int, token string) (int, error)

	// TaxRate is the workspace's sales tax rate in percent (0 for none).
	TaxRate(ctx context.Context, workspaceID int) (float64, error)
	// SetTaxRate changes it (0 to domain.MaxSalesTaxRate).
	SetTaxRate(ctx context.Context, workspaceID int, rate float64) error
}

type orderRepository struct {
	repos *Repositories
}

func NewOrderRepository(r *Repositories) OrderRepository {
	return &orderRepository{repos: r}
}

func (r *orderRepository) Create(ctx context.Context, o domain.Order) (domain.Order, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.Order{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if o, err = createOrder(ctx, tx, o); err != nil {
		return domain.Order{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

func (r *orderRepository) CreateSale(ctx context.Context, o domain.Order, payments []domain.InvoicePayment, recordedBy int, issue time.Time) (domain.Order, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.Order{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if o, err = createOrder(ctx, tx, o); err != nil {
		return domain.Order{}, err
	}

	var paid int64
	for _, p := range payments {
		paid += domain.Cents(p.Amount)
	}
	if paid != domain.Cents(o.Total) {
		return domain.Order{}, &ErrPaymentTotal{Total: o.Total}
	}

	// The workspace row is locked by createOrder, which also serialises
	// invoice numbering.
	if err := tx.QueryRow(ctx, `
		INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, status)
		SELECT $1, (SELECT COALESCE(MAX(number), 0) + 1 FROM invoices WHERE workspace_id = $1),
		       o.id, $3, $3, o.total, 'unpaid'
		FROM orders o WHERE o.id = $2
		RETURNING id, number`,
		o.WorkspaceID, o.ID, issue,
	).Scan(&o.InvoiceID, &o.InvoiceNumber); err != nil {
		return domain.Order{}, fmt.Errorf("insert invoice: %w", err)
	}
	for _, p := range payments {
		if p.PaidOn.IsZero() {
			p.PaidOn = issue
		}
		if err := insertPayment(ctx, tx, o.WorkspaceID, o.InvoiceID, p, recordedBy, p.RecordedBy); err != nil {
			return domain.Order{}, err
		}
		p.InvoiceID = o.InvoiceID
		o.Payments = append(o.Payments, p)
	}
	if paid == 0 {
		// Nothing to pay (everything was discounted): the invoice is paid.
		if _, err := tx.Exec(ctx,
			`UPDATE invoices SET status = 'paid', paid_on = $2, updated_at = NOW() WHERE id = $1`, o.InvoiceID, issue); err != nil {
			return domain.Order{}, fmt.Errorf("settle invoice: %w", err)
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE orders SET status = $2, updated_at = NOW() WHERE id = $1`, o.ID, domain.OrderStatusFulfilled); err != nil {
		return domain.Order{}, fmt.Errorf("fulfil: %w", err)
	}
	o.Status = domain.OrderStatusFulfilled

	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

// walkInCustomer finds or creates the workspace's walk-in customer, inside
// tx (whose workspace row is already locked).
func walkInCustomer(ctx context.Context, tx pgx.Tx, workspaceID int) (int, error) {
	var id int
	err := tx.QueryRow(ctx,
		`SELECT id FROM customers WHERE workspace_id = $1 AND is_walk_in`, workspaceID).Scan(&id)
	if err == nil {
		// It may have been made inactive by hand; walk-in sales still work.
		_, err = tx.Exec(ctx, `UPDATE customers SET status = 'active', updated_at = NOW() WHERE id = $1 AND status <> 'active'`, id)
		return id, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("walk-in customer: %w", err)
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO customers (workspace_id, company, notes, status, is_walk_in)
		VALUES ($1, 'Walk-in customer', 'Sales to customers who did not give their details.', 'active', TRUE)
		RETURNING id`, workspaceID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create walk-in customer: %w", err)
	}
	return id, nil
}

// createOrder is Create inside tx.
func createOrder(ctx context.Context, tx pgx.Tx, o domain.Order) (domain.Order, error) {
	// Serialise order numbering within the workspace, and read its tax rate.
	var taxRate float64
	if err := tx.QueryRow(ctx,
		`SELECT sales_tax_rate::float8 FROM workspaces WHERE id = $1 FOR UPDATE`, o.WorkspaceID).Scan(&taxRate); err != nil {
		return domain.Order{}, fmt.Errorf("lock workspace: %w", err)
	}

	if o.ClientToken != "" {
		var id int
		err := tx.QueryRow(ctx,
			`SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, o.WorkspaceID, o.ClientToken).Scan(&id)
		if err == nil {
			return domain.Order{}, &ErrAlreadyPlaced{ID: id}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return domain.Order{}, fmt.Errorf("check token: %w", err)
		}
	}

	if o.WalkIn {
		id, err := walkInCustomer(ctx, tx, o.WorkspaceID)
		if err != nil {
			return domain.Order{}, err
		}
		o.CustomerID = id
	}

	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(NULLIF(TRIM(first_name || ' ' || last_name), ''), company)
		 FROM customers WHERE id = $1 AND workspace_id = $2 AND status = 'active'
		 FOR SHARE`,
		o.CustomerID, o.WorkspaceID,
	).Scan(&o.CustomerName); errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, ErrNotFound
	} else if err != nil {
		return domain.Order{}, fmt.Errorf("customer: %w", err)
	}

	// Lock the products in id order (avoids deadlocks between orders).
	ids := make([]int, len(o.Items))
	for i, it := range o.Items {
		ids[i] = it.ProductID
	}
	rows, err := tx.Query(ctx, `
		SELECT id, sku, name, price::float8, stock_quantity
		FROM products
		WHERE workspace_id = $1 AND id = ANY($2) AND status = 'active'
		ORDER BY id
		FOR UPDATE`, o.WorkspaceID, ids)
	if err != nil {
		return domain.Order{}, fmt.Errorf("lock products: %w", err)
	}
	type stock struct {
		sku, name string
		price     float64
		qty       int
	}
	products := map[int]stock{}
	for rows.Next() {
		var id int
		var s stock
		if err := rows.Scan(&id, &s.sku, &s.name, &s.price, &s.qty); err != nil {
			rows.Close()
			return domain.Order{}, fmt.Errorf("scan product: %w", err)
		}
		products[id] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return domain.Order{}, fmt.Errorf("products: %w", err)
	}

	lines := make([]domain.PriceLine, len(o.Items))
	for i, it := range o.Items {
		p, ok := products[it.ProductID]
		if !ok {
			return domain.Order{}, ErrNotFound
		}
		if p.qty < it.Quantity {
			return domain.Order{}, &ErrInsufficientStock{Product: p.name, Available: p.qty}
		}
		o.Items[i].SKU, o.Items[i].Name, o.Items[i].UnitPrice = p.sku, p.name, p.price
		lines[i] = domain.PriceLine{UnitCents: domain.Cents(p.price), Quantity: it.Quantity, Discount: it.LineDiscount}
	}
	if o.TaxExempt {
		taxRate = 0
	}
	priced, totals, err := domain.PriceSale(lines, o.OrderDiscount, taxRate, false)
	if err != nil {
		return domain.Order{}, err
	}

	if err := tx.QueryRow(ctx, `
		INSERT INTO orders (workspace_id, number, customer_id, order_date, status, notes, client_token)
		VALUES ($1, (SELECT COALESCE(MAX(number), 0) + 1 FROM orders WHERE workspace_id = $1), $2, $3, $4, $5, $6)
		RETURNING id, number, created_at, updated_at`,
		o.WorkspaceID, o.CustomerID, o.OrderDate, o.Status, o.Notes, o.ClientToken,
	).Scan(&o.ID, &o.Number, &o.CreatedAt, &o.UpdatedAt); err != nil {
		return domain.Order{}, fmt.Errorf("insert order: %w", err)
	}

	for i, it := range o.Items {
		// The price is read from the locked product row, so the stored
		// price is exactly what NUMERIC holds; the line total must match
		// what was priced above.
		if err := tx.QueryRow(ctx, `
			INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, discount, line_total)
			SELECT $1, id, sku, name, $3::int, price, $4::numeric, price * $3::int - $4::numeric FROM products WHERE id = $2
			RETURNING unit_price::float8, discount::float8, line_total::float8`,
			o.ID, it.ProductID, it.Quantity, domain.DecimalString(priced[i].Discount),
		).Scan(&o.Items[i].UnitPrice, &o.Items[i].Discount, &o.Items[i].LineTotal); err != nil {
			return domain.Order{}, fmt.Errorf("insert item: %w", err)
		}
		if domain.Cents(o.Items[i].LineTotal) != priced[i].Net {
			return domain.Order{}, fmt.Errorf("line %d: stored total %.2f does not match priced %d cents", i, o.Items[i].LineTotal, priced[i].Net)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE products SET stock_quantity = stock_quantity - $2, updated_at = NOW() WHERE id = $1`,
			it.ProductID, it.Quantity); err != nil {
			return domain.Order{}, fmt.Errorf("take stock: %w", err)
		}
	}

	o.TaxRate = taxRate
	if err := tx.QueryRow(ctx, `
		UPDATE orders SET subtotal = $2::numeric, discount = $3::numeric, tax_rate = $4, tax = $5::numeric, total = $6::numeric
		WHERE id = $1
		RETURNING subtotal::float8, discount::float8, tax::float8, total::float8`,
		o.ID, domain.DecimalString(totals.Subtotal), domain.DecimalString(totals.OrderDiscount), taxRate,
		domain.DecimalString(totals.Tax), domain.DecimalString(totals.Total),
	).Scan(&o.Subtotal, &o.Discount, &o.Tax, &o.Total); err != nil {
		return domain.Order{}, fmt.Errorf("total: %w", err)
	}
	return o, nil
}

func (r *orderRepository) Get(ctx context.Context, workspaceID, orderID int) (domain.Order, error) {
	var o domain.Order
	err := r.repos.DB.QueryRow(ctx, `
		SELECT o.id, o.workspace_id, o.number, o.customer_id,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       o.order_date, o.status, o.notes, o.subtotal::float8, o.discount::float8, o.tax_rate::float8,
		       o.tax::float8, o.total::float8, o.created_at, o.updated_at,
		       COALESCE(i.id, 0), COALESCE(i.number, 0)
		FROM orders o
		JOIN customers c ON c.id = o.customer_id
		LEFT JOIN invoices i ON i.order_id = o.id
		WHERE o.id = $1 AND o.workspace_id = $2`, orderID, workspaceID,
	).Scan(&o.ID, &o.WorkspaceID, &o.Number, &o.CustomerID, &o.CustomerName,
		&o.OrderDate, &o.Status, &o.Notes, &o.Subtotal, &o.Discount, &o.TaxRate,
		&o.Tax, &o.Total, &o.CreatedAt, &o.UpdatedAt,
		&o.InvoiceID, &o.InvoiceNumber)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, ErrNotFound
	}
	if err != nil {
		return domain.Order{}, fmt.Errorf("get order: %w", err)
	}

	items, err := r.repos.DB.Query(ctx, `
		SELECT product_id, sku, name, quantity, unit_price::float8, discount::float8, line_total::float8
		FROM order_items WHERE order_id = $1 ORDER BY id`, o.ID)
	if err != nil {
		return domain.Order{}, fmt.Errorf("get items: %w", err)
	}
	for items.Next() {
		var it domain.OrderItem
		if err := items.Scan(&it.ProductID, &it.SKU, &it.Name, &it.Quantity, &it.UnitPrice, &it.Discount, &it.LineTotal); err != nil {
			items.Close()
			return domain.Order{}, fmt.Errorf("scan item: %w", err)
		}
		o.Items = append(o.Items, it)
	}
	items.Close()
	if err := items.Err(); err != nil {
		return domain.Order{}, fmt.Errorf("get items: %w", err)
	}

	if o.InvoiceID == 0 {
		return o, nil
	}
	pays, err := r.repos.DB.Query(ctx, `
		SELECT id, paid_on, amount::float8, method, reference, note, recorded_by_email, created_at
		FROM invoice_payments WHERE invoice_id = $1 AND workspace_id = $2 ORDER BY id`, o.InvoiceID, workspaceID)
	if err != nil {
		return domain.Order{}, fmt.Errorf("get payments: %w", err)
	}
	defer pays.Close()
	for pays.Next() {
		p := domain.InvoicePayment{InvoiceID: o.InvoiceID}
		if err := pays.Scan(&p.ID, &p.PaidOn, &p.Amount, &p.Method, &p.Reference, &p.Note, &p.RecordedBy, &p.CreatedAt); err != nil {
			return domain.Order{}, fmt.Errorf("scan payment: %w", err)
		}
		o.Payments = append(o.Payments, p)
	}
	return o, pays.Err()
}

func (r *orderRepository) PlacedWith(ctx context.Context, workspaceID int, token string) (int, error) {
	if token == "" {
		return 0, nil
	}
	var id int
	err := r.repos.DB.QueryRow(ctx,
		`SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, workspaceID, token).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("order by token: %w", err)
	}
	return id, nil
}

func (r *orderRepository) TaxRate(ctx context.Context, workspaceID int) (float64, error) {
	var rate float64
	err := r.repos.DB.QueryRow(ctx, `SELECT sales_tax_rate::float8 FROM workspaces WHERE id = $1`, workspaceID).Scan(&rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("tax rate: %w", err)
	}
	return rate, nil
}

func (r *orderRepository) SetTaxRate(ctx context.Context, workspaceID int, rate float64) error {
	tag, err := r.repos.DB.Exec(ctx,
		`UPDATE workspaces SET sales_tax_rate = round($2::numeric, 3), updated_at = NOW() WHERE id = $1`, workspaceID, rate)
	if err != nil {
		return fmt.Errorf("set tax rate: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *orderRepository) List(ctx context.Context, workspaceID, limit int) ([]domain.Order, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.id, o.workspace_id, o.number, o.customer_id,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       o.order_date, o.status, o.notes, o.subtotal::float8, o.discount::float8, o.tax_rate::float8,
		       o.tax::float8, o.total::float8, o.created_at, o.updated_at,
		       COALESCE(i.id, 0), COALESCE(i.number, 0)
		FROM orders o
		JOIN customers c ON c.id = o.customer_id
		LEFT JOIN invoices i ON i.order_id = o.id
		WHERE o.workspace_id = $1
		ORDER BY o.number DESC
		LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	var out []domain.Order
	index := map[int]int{}
	ids := []int{}
	for rows.Next() {
		var o domain.Order
		if err := rows.Scan(&o.ID, &o.WorkspaceID, &o.Number, &o.CustomerID, &o.CustomerName,
			&o.OrderDate, &o.Status, &o.Notes, &o.Subtotal, &o.Discount, &o.TaxRate,
			&o.Tax, &o.Total, &o.CreatedAt, &o.UpdatedAt,
			&o.InvoiceID, &o.InvoiceNumber); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan order: %w", err)
		}
		index[o.ID] = len(out)
		ids = append(ids, o.ID)
		out = append(out, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	if len(ids) == 0 {
		return out, nil
	}

	items, err := r.repos.DB.Query(ctx, `
		SELECT order_id, product_id, sku, name, quantity, unit_price::float8, discount::float8, line_total::float8
		FROM order_items WHERE order_id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	defer items.Close()
	for items.Next() {
		var orderID int
		var it domain.OrderItem
		if err := items.Scan(&orderID, &it.ProductID, &it.SKU, &it.Name, &it.Quantity, &it.UnitPrice, &it.Discount, &it.LineTotal); err != nil {
			return nil, fmt.Errorf("scan item: %w", err)
		}
		o := &out[index[orderID]]
		o.Items = append(o.Items, it)
	}
	return out, items.Err()
}

func (r *orderRepository) SetStatus(ctx context.Context, workspaceID, orderID int, status string) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var current string
	if err := tx.QueryRow(ctx,
		`SELECT status FROM orders WHERE id = $1 AND workspace_id = $2 FOR UPDATE`,
		orderID, workspaceID).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("lock order: %w", err)
	}
	if current != domain.OrderStatusOpen {
		return ErrStatusChange
	}

	if status == domain.OrderStatusCancelled {
		var invoiced bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM invoices WHERE order_id = $1 AND status <> 'void')`,
			orderID).Scan(&invoiced); err != nil {
			return fmt.Errorf("check invoice: %w", err)
		}
		if invoiced {
			return ErrOrderInvoiced
		}
		if _, err := tx.Exec(ctx, `
			UPDATE products p SET stock_quantity = p.stock_quantity + i.qty, updated_at = NOW()
			FROM (SELECT product_id, SUM(quantity) AS qty FROM order_items WHERE order_id = $1 GROUP BY product_id) i
			WHERE p.id = i.product_id`, orderID); err != nil {
			return fmt.Errorf("restock: %w", err)
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE orders SET status = $2, updated_at = NOW() WHERE id = $1`, orderID, status); err != nil {
		return fmt.Errorf("set status: %w", err)
	}
	return tx.Commit(ctx)
}
