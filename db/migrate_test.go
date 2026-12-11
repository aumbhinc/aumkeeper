package db

import (
	"context"
	"io/fs"
	"os"
	"strings"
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
	names, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		version := strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".up.sql")
		var recorded bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)", version).Scan(&recorded); err != nil || !recorded {
			t.Fatalf("migration %s not recorded: %v", version, err)
		}
	}
	if n < len(names) {
		t.Fatalf("want at least %d recorded migrations, got %d", len(names), n)
	}
	if _, err := pool.Exec(ctx, "SELECT employee_code, tax_file_status FROM staff LIMIT 0"); err != nil {
		t.Fatalf("staff columns missing: %v", err)
	}
}

func TestBillingIntervalsPreserveLegacyTerms(t *testing.T) {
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
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE subscriptions (plan text, paid_through date);
		CREATE TEMP TABLE plan_orders (plan text, months_paid integer);
		INSERT INTO subscriptions VALUES ('specialist', '2027-01-31'), ('standard', '2027-02-28');
		INSERT INTO plan_orders VALUES ('specialist', 2), ('standard', NULL);
	`); err != nil {
		t.Fatal(err)
	}
	migration, err := migrationFiles.ReadFile("migrations/000047_billing_intervals.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	var subscriptions, orders int
	if err := tx.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM subscriptions WHERE billing_interval = 'month' AND
		   (plan, unit_price_cents, paid_through) IN
		   (('specialist', 200000, DATE '2027-01-31'), ('standard', 6900, DATE '2027-02-28'))),
		  (SELECT count(*) FROM plan_orders WHERE billing_interval = 'month' AND weeks_paid IS NULL AND
		   ((plan = 'specialist' AND unit_price_cents = 200000 AND months_paid = 2)
		    OR (plan = 'standard' AND unit_price_cents = 6900 AND months_paid IS NULL)))
	`).Scan(&subscriptions, &orders); err != nil {
		t.Fatal(err)
	}
	if subscriptions != 2 || orders != 2 {
		t.Fatalf("preserved %d subscriptions and %d orders, want 2 each", subscriptions, orders)
	}
}
