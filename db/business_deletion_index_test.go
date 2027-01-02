package db

import (
	"context"
	"os"
	"regexp"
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
		{"order_items", "pack_id"},
		{"stock_count_lines", "movement_id"}, {"stock_count_lines", "product_id"},
		{"stock_count_areas", "count_id"}, {"stock_count_area_lines", "product_id"}, {"stock_counts", "joined_into"},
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

// Rolling the migration back removes every index it created. The down file
// runs in a transaction that is rolled back, so the database keeps them.
func TestBusinessDeletionIndexesRollBack(t *testing.T) {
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
	const migration = "migrations/202612240222_business_deletion_indexes"
	up, err := os.ReadFile(migration + ".up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile(migration + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`CREATE INDEX IF NOT EXISTS (\w+)`).FindAllStringSubmatch(string(up), -1) {
		names = append(names, m[1])
	}
	if len(names) == 0 {
		t.Fatal("no indexes found in the up file")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	count := func() (n int) {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ANY($1)`, names).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != len(names) {
		t.Fatalf("%d of the %d indexes exist after migrating", n, len(names))
	}
	if _, err := tx.Exec(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Errorf("the down file leaves %d of the %d indexes", n, len(names))
	}
}
