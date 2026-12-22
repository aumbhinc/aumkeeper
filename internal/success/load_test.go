package success_test

// Load reads each business's lifecycle from its own records (#1192). The
// test runs in a transaction that is rolled back. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"os"
	"strings"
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
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, stock_quantity, status, online_published, online_pickup)
		VALUES ($1, 'TEA', 'Tea', 10, 10, 5, 'active', true, true)`, live)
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
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, status, online_published)
		VALUES ($1, 'GLASS', 'Window repair', 150, 150, 'active', true)`, service)

	// Quote items, as Go Online publishes them (review of #1195): an
	// unpriced one in a live store, a priced one, and the same in a store
	// that is switched off.
	quotes := business("success-quotes@example.test", "Success Quotes")
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled)
		VALUES ($1, 'success-quotes-test', 'Success Quotes', true)`, quotes)
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, status, online_published, online_inquiry)
		VALUES ($1, 'Q1', 'Custom mirror', 0, 0, 'active', true, true),
		       ($1, 'Q2', 'Glass cut', 25, 25, 'active', true, true)`, quotes)
	off := business("success-off@example.test", "Success Off")
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled)
		VALUES ($1, 'success-off-test', 'Success Off', false)`, off)
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, status, online_published, online_inquiry)
		VALUES ($1, 'Q3', 'Custom door', 0, 0, 'active', true, true)`, off)

	// A store whose only online order was cancelled.
	cancelled := business("success-cancelled@example.test", "Success Cancelled")
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, stock_quantity, status, online_published, online_pickup)
		VALUES ($1, 'BUN', 'Bun', 3, 3, 5, 'active', true, true)`, cancelled)
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address)
		VALUES ($1, 'success-cancelled-test', 'Success Cancelled', true, '1 Side St')`, cancelled)
	var guest int64
	if err := tx.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'Guest', 'guest2@example.test', 'active', 'retail') RETURNING id`, cancelled).Scan(&guest); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, channel, created_at)
		VALUES ($1, 1, $2, CURRENT_DATE, 'cancelled', 3, 'online_pickup', $3)`, cancelled, guest, now.Add(-30*time.Hour))

	// An online order the owner marked ready: it waits for the customer to
	// collect it, which is not the owner leaving an order waiting.
	ready := business("success-ready@example.test", "Success Ready")
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, stock_quantity, status, online_published, online_pickup)
		VALUES ($1, 'JAM', 'Jam', 6, 6, 5, 'active', true, true)`, ready)
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address)
		VALUES ($1, 'success-ready-test', 'Success Ready', true, '2 Side St')`, ready)
	var buyer, readyOrder int64
	if err := tx.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'Guest', 'guest3@example.test', 'active', 'retail') RETURNING id`, ready).Scan(&buyer); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, channel, created_at)
		VALUES ($1, 1, $2, CURRENT_DATE, 'open', 6, 'online_pickup', $3) RETURNING id`, ready, buyer, now.Add(-30*time.Hour)).Scan(&readyOrder); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO pickup_workflows (order_id, stage, ready_at) VALUES ($1, 'ready', $2)`, readyOrder, now.Add(-29*time.Hour))

	// Two online orders placed 50 hours ago with a booked pickup time: one
	// for two hours from now, which isn't late, and one whose slot was 26
	// hours ago, which is (review of #1195).
	booked := business("success-booked@example.test", "Success Booked")
	exec(`INSERT INTO products (workspace_id, sku, name, price, online_price, stock_quantity, status, online_published, online_pickup)
		VALUES ($1, 'PIE', 'Pie', 8, 8, 5, 'active', true, true)`, booked)
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address)
		VALUES ($1, 'success-booked-test', 'Success Booked', true, '3 Side St')`, booked)
	var diner int64
	if err := tx.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'Guest', 'guest4@example.test', 'active', 'retail') RETURNING id`, booked).Scan(&diner); err != nil {
		t.Fatal(err)
	}
	for i, slot := range []time.Duration{2 * time.Hour, -26 * time.Hour} {
		var order int64
		if err := tx.QueryRow(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date, status, total, channel, created_at)
			VALUES ($1, $2, $3, CURRENT_DATE, 'open', 8, 'online_pickup', $4) RETURNING id`, booked, i+1, diner, now.Add(-50*time.Hour)).Scan(&order); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO pickup_order_slots (order_id, workspace_id, slot_start, slot_end) VALUES ($1, $2, $3, $4)`,
			order, booked, now.Add(slot), now.Add(slot+15*time.Minute))
	}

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
	if b := got[booked]; b.OrdersWaiting != 1 || b.OpenPickups != 2 {
		t.Errorf("booked pickups: waiting %d (want 1, the slot 26 hours ago), open %d", b.OrdersWaiting, b.OpenPickups)
	}
	if r := got[ready]; r.OrdersWaiting != 0 || r.OpenPickups != 1 || r.NeedsPerson {
		t.Errorf("order marked ready, waiting for the customer: %+v", r.Signals)
	}
	q := got[quotes]
	if q.Stage != success.Live || q.PublishedCount != 2 || q.InquiryCount != 2 || q.OrderableCount != 0 || q.Obstacle != "" {
		t.Errorf("store with quote items: stage %v, %+v, obstacle %q", q.Stage, q.Signals, q.Obstacle)
	}
	if _, body, _ := success.OwnerDraft(q); strings.Contains(body, "price") {
		t.Errorf("quote store draft asks for prices: %q", body)
	}
	if o := got[off]; o.Stage != success.Online || o.PublishedCount != 1 || o.InquiryCount != 1 || o.Obstacle != "Store is off" {
		t.Errorf("switched-off store with a quote item: stage %v, %+v, obstacle %q", o.Stage, o.Signals, o.Obstacle)
	}
	c := got[cancelled]
	if c.Stage != success.Live || c.OpenPickups != 0 || c.OrdersWaiting != 0 || c.NeedsPerson ||
		strings.Contains(c.Next, "fulfill") || strings.Contains(c.Next, "hand it over") {
		t.Errorf("store whose only order was cancelled: stage %v, next %q, %+v", c.Stage, c.Next, c.Signals)
	}
	if e := got[empty]; e.Stage != success.Registered || e.Next == "" {
		t.Errorf("empty business: %+v", e)
	}
	if len(list) > 0 && !list[0].NeedsPerson {
		t.Error("a business needing a person must come first")
	}
}

// LoadAll reads past the newest Limit businesses, so a background check
// never ignores older ones.
func TestLoadAllReadsPastTheFirstPage(t *testing.T) {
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
	// Limit+1 businesses created at the same moment: the page boundary
	// falls inside equal timestamps, which the id breaks.
	rows, err := tx.Query(ctx, `INSERT INTO workspaces (name, created_at)
		SELECT 'Paging ' || g, now() - interval '400 days' FROM generate_series(1, $1) g RETURNING id`, success.Limit+1)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		want[id] = true
	}
	rows.Close()
	all, err := success.LoadAll(ctx, tx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]int{}
	for _, c := range all {
		seen[c.WorkspaceID]++
	}
	for id := range want {
		if seen[id] != 1 {
			t.Fatalf("workspace %d read %d times, want once", id, seen[id])
		}
	}
	if _, truncated, err := success.Load(ctx, tx, time.Now()); err != nil || !truncated {
		t.Fatalf("Load should still stop at one page: truncated=%v err=%v", truncated, err)
	}
}
