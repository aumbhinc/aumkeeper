package repository

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Orders that are invoiced, or that fail, must never hold back the rest,
// and expiry racing a staff decline restocks once (#527, review of #829).
func TestExpireUnacceptedNeverBlocks(t *testing.T) {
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
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	email := "expblock-" + suffix + "@example.test"
	ws := newWorkspace(t, ctx, pool, email)
	var actor domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&actor.ID, &actor.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "expblock-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Block", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 100, 'active', true, true, 5) RETURNING id`, ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	n := 0
	place := func(age time.Duration) int {
		t.Helper()
		n++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("expblock-guest-order-token-%s-%03d", suffix, n), ExpectedCents: 1000, UnitPrices: []int64{500},
			Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE orders SET created_at = NOW() - $2::bigint * INTERVAL '1 second' WHERE id = $1`, o.ID, int64(age/time.Second)); err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	one := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	status := func(id int) string { return one(`SELECT status FROM orders WHERE id = $1`, id) }
	restocks := func(id int) string {
		return one(`SELECT count(*)::text FROM stock_movements WHERE order_id = $1 AND reason = $2`, id, domain.StockCancelled)
	}
	repo := NewPickupWorkflowRepository(New(pool))

	// 1. Invoiced orders, older than everything else and more than a batch.
	for i := 0; i < 3; i++ {
		id := place(200 * time.Hour)
		if _, err := pool.Exec(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount)
			VALUES ($1, $2, $3, CURRENT_DATE, CURRENT_DATE, 10)`, ws.ID, 90000+i, id); err != nil {
			t.Fatal(err)
		}
	}
	later := place(50 * time.Hour)
	res, err := repo.ExpireUnaccepted(ctx, time.Now(), 0, 3) // batch of 3
	if err != nil {
		t.Fatal(err)
	}
	if status(later) != domain.OrderStatusCancelled || restocks(later) != "1" {
		t.Errorf("invoiced orders blocked a later one: %+v, status %s", res, status(later))
	}
	if one(`SELECT count(*)::text FROM orders o WHERE workspace_id = $1 AND status = 'open' AND EXISTS (SELECT 1 FROM invoices i WHERE i.order_id = o.id)`, ws.ID) != "3" {
		t.Error("an invoiced order was cancelled")
	}

	// 2. A failing order does not stop the run, and a full batch of failing
	// orders does not hide the ones behind it. The error still comes back.
	fn := "expfail_" + suffix
	var failing []int
	for i := 0; i < 3; i++ {
		failing = append(failing, place(100*time.Hour))
	}
	ok1, ok2 := place(60*time.Hour), place(55*time.Hour)
	for _, id := range failing {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`
			CREATE OR REPLACE FUNCTION %s_%d() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$ LANGUAGE plpgsql;
			CREATE TRIGGER %s_%d BEFORE UPDATE ON orders FOR EACH ROW WHEN (NEW.id = %d AND NEW.status = 'cancelled') EXECUTE FUNCTION %s_%d();`,
			fn, id, fn, id, id, fn, id)); err != nil {
			t.Fatal(err)
		}
		id := id
		defer pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s_%d ON orders; DROP FUNCTION IF EXISTS %s_%d()`, fn, id, fn, id))
	}
	res, err = repo.ExpireUnaccepted(ctx, time.Now(), 0, 3)
	if err == nil || res.Failed < 3 {
		t.Errorf("failures should be returned: %+v, %v", res, err)
	}
	for _, id := range []int{ok1, ok2} {
		if status(id) != domain.OrderStatusCancelled || restocks(id) != "1" {
			t.Errorf("order %d behind failing ones: %s, restocks %s", id, status(id), restocks(id))
		}
	}
	for _, id := range failing {
		if status(id) != domain.OrderStatusOpen || restocks(id) != "0" {
			t.Errorf("failing order %d changed: %s, restocks %s", id, status(id), restocks(id))
		}
	}

	// 3. Expiry against a staff decline of the same order: one restock,
	// whoever wins, repeated.
	for round := 0; round < 10; round++ {
		id := place(51 * time.Hour)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = repo.Transition(ctx, ws.ID, id, PickupAction{Action: "decline", Version: 0, EventKey: fmt.Sprintf("staff-%s-%d", suffix, id), Reason: "Out of tea", Actor: actor})
		}()
		go func() {
			defer wg.Done()
			_, _ = repo.ExpireUnaccepted(ctx, time.Now(), 0, 0)
		}()
		wg.Wait()
		if status(id) != domain.OrderStatusCancelled || restocks(id) != "1" ||
			one(`SELECT count(*)::text FROM pickup_events WHERE order_id = $1 AND action = 'decline'`, id) != "1" {
			t.Errorf("round %d: %s, restocks %s", round, status(id), restocks(id))
		}
	}
}
