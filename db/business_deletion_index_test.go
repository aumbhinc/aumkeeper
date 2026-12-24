package db

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Deleting a business deletes its invoices, orders, products and stock
// movements, and each one looks up the rows that point at it. Those lookups
// need an index, or each reads every business's rows (#1511).
func TestBusinessDeletionIndexed(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, ref := range [][2]string{
		{"stock_movements", "order_id"}, {"order_items", "product_id"},
		{"stock_count_lines", "movement_id"}, {"stock_count_lines", "product_id"},
		{"stock_receipts", "movement_id"}, {"invoice_emails", "invoice_id"},
		{"assistant_drafts", "order_id"}, {"support_cases", "order_id"},
	} {
		table, column := ref[0], ref[1]
		var indexed bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_index i
				JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
				WHERE i.indrelid = $1::text::regclass AND i.indisvalid AND a.attname = $2)`, table, column).Scan(&indexed); err != nil {
			t.Fatal(err)
		}
		if !indexed {
			t.Errorf("%s(%s) has no index", table, column)
		}
	}
}
