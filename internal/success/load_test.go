package success_test

// Load reads each business's lifecycle from its own records (#1192). The
// test runs in a transaction that is rolled back. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	migrations "aumkeeper/db"
	"aumkeeper/internal/success"
)

func TestLoadReadsEachBusinessFromItsRecords(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	now := time.Now()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	business := func(email, name string) int64 {
		t.Helper()
		var user, ws int64
		if err := tx.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, email).Scan(&user); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ($1, $2) RETURNING id`, name, user).Scan(&ws); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, ws, user)
		return ws
	}

	// A live store with one orderable product and an online order left
	// open for 30 hours.
	live := business("success-live@example.test", "Success Live")
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup)
		VALUES ($1, 'TEA', 'Tea', 10, 5, 'active', true, true)`, live)
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address)
		VALUES ($1, 'success-live-test', 'Success Live', true, '12 Main St')`, live)
	var customer int64
	if err := tx.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'Guest', 'guest@example.test', 'active', 'retail') RETURNING id`, live).Scan(&customer); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, channel, created_at)
		VALUES ($1, 1, $2, CURRENT_DATE, 'open', 10, 'online_pickup', $3)`, live, customer, now.Add(-30*time.Hour))

	// A published product with no way to receive it (a service business).
	service := business("success-service@example.test", "Success Service")
	exec(`INSERT INTO products (workspace_id, sku, name, price, status, online_published)
		VALUES ($1, 'GLASS', 'Window repair', 150, 'active', true)`, service)

	// Signed up, nothing else.
	empty := business("success-empty@example.test", "Success Empty")

	list, _, err := success.Load(ctx, tx, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]success.Customer{}
	for _, c := range list {
		got[c.WorkspaceID] = c
	}

	l := got[live]
	if l.Stage != success.FirstOrder || l.OrdersWaiting != 1 || !l.NeedsPerson || l.OwnerEmail != "success-live@example.test" {
		t.Errorf("live store: %+v", l)
	}
	if !l.StoreEnabled || l.PublishedCount != 1 || l.OrderableCount != 1 {
		t.Errorf("live store signals: %+v", l.Signals)
	}
	s := got[service]
	if s.Stage != success.Online || s.PublishedCount != 1 || s.OrderableCount != 0 {
		t.Errorf("service business: %+v", s)
	}
	if e := got[empty]; e.Stage != success.Registered || e.Next == "" {
		t.Errorf("empty business: %+v", e)
	}
	if len(list) > 0 && !list[0].NeedsPerson {
		t.Error("a business needing a person must come first")
	}
}
