package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/domain"
)

// HeldForOpenOrders is, by product, the single units on orders still open.
// Placing an order takes them out of stock, so a shelf count must leave
// them out even while they are still in the building. A made-to-order line
// took none.
func HeldForOpenOrders(ctx context.Context, db StockCountDB, workspaceID int) (map[int]int, error) {
	return heldUnits(ctx, db, `
		SELECT i.product_id, SUM(i.quantity * i.pack_units)::int
		FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.workspace_id = $1 AND o.status = $2 AND i.product_id IS NOT NULL AND i.stock_tracked
		GROUP BY i.product_id`, workspaceID, domain.OrderStatusOpen)
}

// HeldWhenCounted is HeldForOpenOrders for one count's products, leaving
// out orders that took stock after the product was counted: their units are
// part of the line's Expected.
func HeldWhenCounted(ctx context.Context, db StockCountDB, workspaceID, countID int) (map[int]int, error) {
	return heldUnits(ctx, db, `
		SELECT i.product_id, SUM(i.quantity * i.pack_units)::int
		FROM stock_count_lines l
		JOIN order_items i ON i.product_id = l.product_id AND i.stock_tracked
		JOIN orders o ON o.id = i.order_id
		WHERE o.workspace_id = $1 AND o.status = $2 AND l.count_id = $3
		  AND EXISTS (SELECT 1 FROM stock_movements m
		      WHERE m.order_id = o.id AND m.product_id = l.product_id AND m.id <= l.last_movement_id)
		GROUP BY i.product_id`, workspaceID, domain.OrderStatusOpen, countID)
}

func heldUnits(ctx context.Context, db StockCountDB, query string, args ...any) (map[int]int, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("held for open orders: %w", err)
	}
	defer rows.Close()
	held := map[int]int{}
	for rows.Next() {
		var id, n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("scan held: %w", err)
		}
		held[id] = n
	}
	return held, rows.Err()
}
