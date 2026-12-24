package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/domain"
)

// HeldForOpenOrders is, by product, the single units on orders still open.
// Placing an order takes them out of stock, so a shelf count must leave
// them out even while they are still in the building.
func HeldForOpenOrders(ctx context.Context, db StockCountDB, workspaceID int) (map[int]int, error) {
	rows, err := db.Query(ctx, `
		SELECT i.product_id, SUM(i.quantity * i.pack_units)::int
		FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.workspace_id = $1 AND o.status = $2 AND i.product_id IS NOT NULL
		GROUP BY i.product_id`, workspaceID, domain.OrderStatusOpen)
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
