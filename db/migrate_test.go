package db

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Runs only against a disposable database. Migrate must be safe to run
// repeatedly and on a database whose tables were created by hand.
func TestMigrateIdempotent(t *testing.T) {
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

	for i := 0; i < 2; i++ {
		if err := Migrate(ctx, pool); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}

	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 4 {
		t.Fatalf("want at least 4 recorded migrations, got %d", n)
	}
	if _, err := pool.Exec(ctx, "SELECT employee_code, tax_file_status FROM staff LIMIT 0"); err != nil {
		t.Fatalf("staff columns missing: %v", err)
	}
	if _, err := pool.Exec(ctx, "SELECT sku, price, stock_quantity, reorder_level FROM products LIMIT 0"); err != nil {
		t.Fatalf("products table missing: %v", err)
	}
}
