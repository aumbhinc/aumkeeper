package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/domain"
)

// PurchasableLimit is how many products PurchasableProducts lists. A
// business with more names the others by typing them (#1395).
const PurchasableLimit = 2000

// PurchasableCount is how many active products a business has whose stock
// is tracked, which an order can name: never a made-to-order dish (#1158).
func PurchasableCount(ctx context.Context, q poReader, ws int) (int, error) {
	var n int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND status = $2 AND track_stock`, ws, domain.ProductStatusActive).Scan(&n); err != nil {
		return 0, fmt.Errorf("count products: %w", err)
	}
	return n, nil
}
