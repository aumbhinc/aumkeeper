package repository

// Inventory movement reconciliation (#538): a read-only check that stock,
// its movements, its receipts and the purchase-order lines tell one story.
// Every stock writer goes through moveStock, so a clean business reports
// nothing; anything listed is drift to look at, not something this fixes.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Kinds of inventory discrepancy.
const (
	// DiscStockVsMovements: a product's stock is not the sum of its movements.
	DiscStockVsMovements = "stock_vs_movements"
	// DiscBalanceChain: a movement's balance is not the previous balance plus its change.
	DiscBalanceChain = "balance_chain"
	// DiscReceiptMovement: a receipt has no stock movement, or its units differ from the movement's.
	DiscReceiptMovement = "receipt_movement"
	// DiscOrderLineUnits: an order line counts received units that its receipts do not add up to.
	DiscOrderLineUnits = "order_line_units"
)

const maxDiscrepancies = 200

// InventoryDiscrepancy is one place where stock records disagree.
type InventoryDiscrepancy struct {
	Kind      string
	ProductID int
	SKU       string
	Name      string
	Detail    string
}

// InventoryDiscrepancies reads the business's stock records and returns
// what disagrees, at most 200 of each kind, oldest first. It writes nothing.
func InventoryDiscrepancies(ctx context.Context, q poReader, ws int) ([]InventoryDiscrepancy, error) {
	var out []InventoryDiscrepancy
	collect := func(kind, sql string, detail func(r pgx.CollectableRow) (InventoryDiscrepancy, error)) error {
		rows, err := q.Query(ctx, sql, ws, maxDiscrepancies)
		if err != nil {
			return fmt.Errorf("reconcile %s: %w", kind, err)
		}
		found, err := pgx.CollectRows(rows, detail)
		if err != nil {
			return fmt.Errorf("reconcile %s: %w", kind, err)
		}
		for i := range found {
			found[i].Kind = kind
		}
		out = append(out, found...)
		return nil
	}

	if err := collect(DiscStockVsMovements, `
		SELECT p.id, p.sku, p.name, p.stock_quantity, COALESCE(SUM(m.change), 0)::int
		FROM products p
		LEFT JOIN stock_movements m ON m.workspace_id = p.workspace_id AND m.product_id = p.id
		WHERE p.workspace_id = $1
		GROUP BY p.id, p.sku, p.name, p.stock_quantity
		HAVING p.stock_quantity <> COALESCE(SUM(m.change), 0)
		ORDER BY p.id LIMIT $2`,
		func(r pgx.CollectableRow) (InventoryDiscrepancy, error) {
			var d InventoryDiscrepancy
			var stock, summed int
			err := r.Scan(&d.ProductID, &d.SKU, &d.Name, &stock, &summed)
			d.Detail = fmt.Sprintf("stock is %d but its movements add up to %d", stock, summed)
			return d, err
		}); err != nil {
		return nil, err
	}

	if err := collect(DiscBalanceChain, `
		SELECT p.id, p.sku, p.name, x.id, x.balance, x.expected
		FROM (
			SELECT m.id, m.product_id, m.balance, LAG(m.balance) OVER (PARTITION BY m.product_id ORDER BY m.id) + m.change AS expected
			FROM stock_movements m WHERE m.workspace_id = $1) x
		JOIN products p ON p.workspace_id = $1 AND p.id = x.product_id
		WHERE x.expected IS NOT NULL AND x.balance <> x.expected
		ORDER BY x.id LIMIT $2`,
		func(r pgx.CollectableRow) (InventoryDiscrepancy, error) {
			var d InventoryDiscrepancy
			var movement int64
			var balance, expected int
			err := r.Scan(&d.ProductID, &d.SKU, &d.Name, &movement, &balance, &expected)
			d.Detail = fmt.Sprintf("movement %d shows a balance of %d, the previous balance plus its change is %d", movement, balance, expected)
			return d, err
		}); err != nil {
		return nil, err
	}

	if err := collect(DiscReceiptMovement, `
		SELECT p.id, p.sku, p.name, r.id, r.units, m.change
		FROM stock_receipts r
		JOIN products p ON p.workspace_id = r.workspace_id AND p.id = r.product_id
		LEFT JOIN stock_movements m ON m.id = r.movement_id
		WHERE r.workspace_id = $1 AND (m.id IS NULL OR m.change <> r.units)
		ORDER BY r.id LIMIT $2`,
		func(r pgx.CollectableRow) (InventoryDiscrepancy, error) {
			var d InventoryDiscrepancy
			var receipt int64
			var units int
			var change *int
			err := r.Scan(&d.ProductID, &d.SKU, &d.Name, &receipt, &units, &change)
			if change == nil {
				d.Detail = fmt.Sprintf("receipt %d of %d units has no stock movement", receipt, units)
			} else {
				d.Detail = fmt.Sprintf("receipt %d is %d units but its movement changed stock by %d", receipt, units, *change)
			}
			return d, err
		}); err != nil {
		return nil, err
	}

	if err := collect(DiscOrderLineUnits, `
		SELECT p.id, p.sku, p.name, o.number, l.received_units * l.pack_units, COALESCE(SUM(r.units), 0)::int
		FROM purchase_order_lines l
		JOIN purchase_orders o ON o.workspace_id = l.workspace_id AND o.id = l.po_id
		JOIN products p ON p.workspace_id = l.workspace_id AND p.id = l.product_id
		LEFT JOIN stock_receipts r ON r.workspace_id = l.workspace_id AND r.po_line_id = l.id
		WHERE l.workspace_id = $1
		GROUP BY l.id, l.received_units, l.pack_units, o.number, p.id, p.sku, p.name
		HAVING l.received_units * l.pack_units <> COALESCE(SUM(r.units), 0)
		ORDER BY l.id LIMIT $2`,
		func(r pgx.CollectableRow) (InventoryDiscrepancy, error) {
			var d InventoryDiscrepancy
			var number, counted, receipts int
			err := r.Scan(&d.ProductID, &d.SKU, &d.Name, &number, &counted, &receipts)
			d.Detail = fmt.Sprintf("PO-%04d counts %d units received but its receipts add up to %d", number, counted, receipts)
			return d, err
		}); err != nil {
		return nil, err
	}
	return out, nil
}
