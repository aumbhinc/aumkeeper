package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// neverCounted is the one rule for stock nobody has ever told us (#1650), as
// SQL on a product p: its stock is 0, nothing ever moved it, and no posted
// stock count found it at 0. An import without a stock column leaves
// products this way, and that 0 is a blank, not an empty shelf. A count that
// was undone says nothing (#1747). Readers in Go use
// domain.Product.NotCounted, which is this expression. A made-to-order
// product (#1158) keeps no stock at all, so it is never "not counted".
//
// ws is the workspace's placeholder, such as "$1". It is not p.workspace_id
// so that the posted counts are read once for the query, not once for each
// product: stock_count_lines has no index by product. A posted count of
// anything but 0 moved the stock, so only lines of 0 matter here.
//
// The products found at 0 are kept as the keys of one jsonb value, which
// Postgres builds once, when first needed, and searches for each product.
// NOT IN, NOT EXISTS and a join each fell back to reading the counts again
// for every product (10 seconds and more for 10,000) when work_mem was
// small, the counts were many or the statistics were old.
func neverCounted(ws string) string {
	return `(p.track_stock AND p.stock_quantity = 0
		AND NOT EXISTS (SELECT 1 FROM stock_movements nm WHERE nm.product_id = p.id AND NOT nm.undone)
		AND NOT COALESCE((SELECT jsonb_object_agg(z.product_id, 0) FROM (
			SELECT DISTINCT nl.product_id FROM stock_counts nc JOIN stock_count_lines nl ON nl.count_id = nc.id
			WHERE nc.workspace_id = ` + ws + ` AND nc.status = 'posted' AND nc.kind = 'count' AND nl.counted = 0
				AND NOT EXISTS (SELECT 1 FROM stock_counts nu WHERE nu.undoes = nc.id)) z) ? p.id::text, false))`
}

// setToZeroNote is the note of a count made by setting stock to 0.
func setToZeroNote(note string) string {
	const text = "Set to 0 on the product page"
	if note == "" {
		return text
	}
	return text + ": " + note
}

// NotCountedProducts is how many active products nobody has counted yet.
func NotCountedProducts(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID int) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM products p
		WHERE p.workspace_id = $1 AND p.status = 'active' AND `+neverCounted("$1"), workspaceID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("products not counted: %w", err)
	}
	return n, nil
}

// countZero remembers that someone said a never-counted product has none. A
// movement cannot record it (its change is never 0), so it is what it is: a
// posted count of one product that found 0. It does nothing for a product
// that was counted before. The caller holds the product's lock or just made
// it.
func countZero(ctx context.Context, tx pgx.Tx, workspaceID, productID int, note string, by domain.User) error {
	if _, err := tx.Exec(ctx, `
		WITH c AS (
			INSERT INTO stock_counts (workspace_id, status, note, created_by, created_email, posted_by, posted_email, posted_at)
			SELECT $1, 'posted', left($3, 300), $4, $5, $4, $5, NOW()
			FROM products p WHERE p.workspace_id = $1 AND p.id = $2 AND `+neverCounted("$1")+`
			RETURNING id)
		INSERT INTO stock_count_lines (count_id, product_id, expected, counted, applied_change)
		SELECT id, $2, 0, 0, 0 FROM c`, workspaceID, productID, note, nullIfZero(by.ID), by.Email); err != nil {
		return fmt.Errorf("record a count of 0: %w", err)
	}
	return nil
}
