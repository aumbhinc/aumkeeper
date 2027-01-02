package repository

import (
	"context"
	"fmt"
	"strings"
)

// CountQuery asks for part of the products a count can name, so that the
// count page of a large catalog never sends all of them (#1395). The zero
// value of a filter means "any".
type CountQuery struct {
	// Text is found in the name, the SKU or any of the product's codes,
	// ignoring case.
	Text          string
	IDs           []int // only these products
	Limit, Offset int
}

// CountableActive counts workspaceID's active and draft products whose stock
// is tracked, the ones a count can name: never a made-to-order dish (#1158).
func CountableActive(ctx context.Context, db StockCountDB, workspaceID int) (int, error) {
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM products p WHERE p.workspace_id = $1 AND `+countableStatus+` AND p.track_stock`, workspaceID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count countable products: %w", err)
	}
	return n, nil
}

// CountableProductsPage is one page of CountableProducts and how many match
// in all.
func CountableProductsPage(ctx context.Context, db StockCountDB, workspaceID int, q CountQuery) ([]CountableProduct, int, error) {
	args := []any{workspaceID}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where := []string{"p.workspace_id = $1", countableStatus, "p.track_stock"}
	if q.IDs != nil {
		where = append(where, "p.id = ANY("+arg(q.IDs)+"::bigint[])")
	}
	// Postgres refuses text it can't store; nothing could match it.
	if text := strings.ReplaceAll(strings.ToValidUTF8(strings.TrimSpace(q.Text), "\uFFFD"), "\x00", "\uFFFD"); text != "" {
		t := arg(text)
		where = append(where, `(strpos(lower(p.name || ' ' || COALESCE(p.sku, '')), lower(`+t+`)) > 0
			OR p.id IN (SELECT c.product_id FROM product_codes c WHERE c.workspace_id = $1 AND strpos(lower(c.code), lower(`+t+`)) > 0))`)
	}
	rows, err := db.Query(ctx, `
		SELECT p.id, p.name, COALESCE(p.sku, ''), COALESCE(p.unit, ''), p.stock_quantity, `+lastMove+`, p.status = 'draft', count(*) OVER ()
		FROM products p WHERE `+strings.Join(where, " AND ")+`
		ORDER BY lower(p.name), p.id
		LIMIT `+arg(max(q.Limit, 0))+` OFFSET `+arg(max(q.Offset, 0)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("countable products: %w", err)
	}
	defer rows.Close()
	var out []CountableProduct
	total := 0
	for rows.Next() {
		var p CountableProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.SKU, &p.Unit, &p.Stock, &p.LastMove, &p.Draft, &total); err != nil {
			return nil, 0, fmt.Errorf("scan countable product: %w", err)
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}
