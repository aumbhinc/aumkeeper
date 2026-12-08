package repository

import (
	"context"
	"errors"
	"fmt"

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

type OrderRepository interface {
	// Create stores the order and its items and takes the quantities out
	// of stock, all in one transaction. It assigns the next order number.
	// ErrNotFound if the customer or a product is not in the workspace
	// (or the product is inactive); *ErrInsufficientStock if stock is short.
	Create(ctx context.Context, o domain.Order) (domain.Order, error)

	// List returns a workspace's most recent orders (newest first), with
	// customer names and items.
	List(ctx context.Context, workspaceID, limit int) ([]domain.Order, error)

	// SetStatus moves an open order to fulfilled or cancelled. Cancelling
	// puts its quantities back into stock. ErrNotFound for an unknown
	// order; ErrStatusChange if the order is not open; ErrOrderInvoiced
	// when cancelling an order whose invoice is not void.
	SetStatus(ctx context.Context, workspaceID, orderID int, status string) error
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

	// Serialise order numbering within the workspace.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, o.WorkspaceID); err != nil {
		return domain.Order{}, fmt.Errorf("lock workspace: %w", err)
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

	for i, it := range o.Items {
		p, ok := products[it.ProductID]
		if !ok {
			return domain.Order{}, ErrNotFound
		}
		if p.qty < it.Quantity {
			return domain.Order{}, &ErrInsufficientStock{Product: p.name, Available: p.qty}
		}
		o.Items[i].SKU, o.Items[i].Name, o.Items[i].UnitPrice = p.sku, p.name, p.price
	}

	if err := tx.QueryRow(ctx, `
		INSERT INTO orders (workspace_id, number, customer_id, order_date, status, notes)
		VALUES ($1, (SELECT COALESCE(MAX(number), 0) + 1 FROM orders WHERE workspace_id = $1), $2, $3, $4, $5)
		RETURNING id, number, created_at, updated_at`,
		o.WorkspaceID, o.CustomerID, o.OrderDate, o.Status, o.Notes,
	).Scan(&o.ID, &o.Number, &o.CreatedAt, &o.UpdatedAt); err != nil {
		return domain.Order{}, fmt.Errorf("insert order: %w", err)
	}

	for i, it := range o.Items {
		// The price is read from the locked product row, so the stored
		// price and total are exactly what NUMERIC holds.
		if err := tx.QueryRow(ctx, `
			INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total)
			SELECT $1, id, sku, name, $3::int, price, price * $3::int FROM products WHERE id = $2
			RETURNING unit_price::float8, line_total::float8`,
			o.ID, it.ProductID, it.Quantity,
		).Scan(&o.Items[i].UnitPrice, &o.Items[i].LineTotal); err != nil {
			return domain.Order{}, fmt.Errorf("insert item: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE products SET stock_quantity = stock_quantity - $2, updated_at = NOW() WHERE id = $1`,
			it.ProductID, it.Quantity); err != nil {
			return domain.Order{}, fmt.Errorf("take stock: %w", err)
		}
	}

	if err := tx.QueryRow(ctx, `
		UPDATE orders SET total = (SELECT COALESCE(SUM(line_total), 0) FROM order_items WHERE order_id = $1)
		WHERE id = $1 RETURNING total::float8`, o.ID,
	).Scan(&o.Total); err != nil {
		return domain.Order{}, fmt.Errorf("total: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, fmt.Errorf("commit: %w", err)
	}
	return o, nil
}

func (r *orderRepository) List(ctx context.Context, workspaceID, limit int) ([]domain.Order, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.id, o.workspace_id, o.number, o.customer_id,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       o.order_date, o.status, o.notes, o.total::float8, o.created_at, o.updated_at,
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
			&o.OrderDate, &o.Status, &o.Notes, &o.Total, &o.CreatedAt, &o.UpdatedAt,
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
		SELECT order_id, product_id, sku, name, quantity, unit_price::float8, line_total::float8
		FROM order_items WHERE order_id = ANY($1) ORDER BY id`, ids)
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
