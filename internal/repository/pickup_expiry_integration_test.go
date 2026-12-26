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

// Orders nobody accepts are cancelled after the expiry, stock returns
// exactly once, and staff actions racing the expiry never double-count (#527).
func TestExpireUnacceptedPickups(t *testing.T) {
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
	email := "expiry-" + suffix + "@example.test"
	ws := newWorkspace(t, ctx, pool, email)
	var actor domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&actor.ID, &actor.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "expiry-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Expiry", PickupAddress: "1 Main St", Enabled: true}); err != nil {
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
			Token: fmt.Sprintf("expiry-guest-order-token-%s-%03d", suffix, n), ExpectedCents: 1000, UnitPrices: []int64{500},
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
	stock := func() string { return one(`SELECT stock_quantity::text FROM products WHERE id = $1`, tea) }
	status := func(id int) string { return one(`SELECT status FROM orders WHERE id = $1`, id) }
	restocks := func(id int) string {
		return one(`SELECT count(*)::text FROM stock_movements WHERE order_id = $1 AND reason = $2`, id, domain.StockCancelled)
	}
	repo := NewPickupWorkflowRepository(New(pool))
	run := func() ExpireResult {
		t.Helper()
		r, err := repo.ExpireUnaccepted(ctx, time.Now(), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	old, fresh, accepted, collected := place(49*time.Hour), place(time.Hour), place(72*time.Hour), place(72*time.Hour)
	for _, id := range []int{accepted, collected} {
		if _, err := repo.Transition(ctx, ws.ID, id, PickupAction{Action: "accept", Version: 0, EventKey: fmt.Sprintf("accept-%s-%d", suffix, id), EstimateMinutes: 10, Actor: actor}); err != nil {
			t.Fatal(err)
		}
	}
	for i, a := range []string{"prepare", "ready", "collect"} {
		if _, err := repo.Transition(ctx, ws.ID, collected, PickupAction{Action: a, Version: i + 1, EventKey: fmt.Sprintf("%s-%s-%d", a, suffix, collected), AllowUnpaid: true, Reason: "test", Actor: actor}); err != nil {
			t.Fatal(err)
		}
	}
	start := stock() // 100 minus four orders of 2
	if start != "92" {
		t.Fatalf("start stock %s", start)
	}

	// The run covers every business, so a shared test database may hold
	// other old orders; assertions below are about this business's orders.
	if r := run(); r.Expired < 1 {
		t.Fatalf("first run: %+v, want the old unaccepted order expired", r)
	}
	if status(old) != domain.OrderStatusCancelled || stock() != "94" || restocks(old) != "1" {
		t.Errorf("old: %s, stock %s, restocks %s", status(old), stock(), restocks(old))
	}
	for name, id := range map[string]int{"fresh": fresh, "accepted": accepted} {
		if status(id) != domain.OrderStatusOpen {
			t.Errorf("%s order was touched: %s", name, status(id))
		}
	}
	if status(collected) != domain.OrderStatusFulfilled {
		t.Errorf("collected order was touched: %s", status(collected))
	}
	if one(`SELECT reason FROM pickup_events WHERE order_id = $1`, old) != "Not accepted within 48 hours" {
		t.Errorf("history reason missing")
	}

	// Repeated and parallel runs change nothing more.
	run()
	if status(old) != domain.OrderStatusCancelled || restocks(old) != "1" || stock() != "94" {
		t.Errorf("repeat run changed the expired order: %s, restocks %s, stock %s", status(old), restocks(old), stock())
	}
	racing := []int{place(50 * time.Hour), place(50 * time.Hour), place(50 * time.Hour)}
	before := stock()
	var wg sync.WaitGroup
	total := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := repo.ExpireUnaccepted(ctx, time.Now(), 0, 0)
			if err != nil {
				t.Error(err)
			}
			total <- r.Expired
		}()
	}
	wg.Wait()
	close(total)
	sum := 0
	for e := range total {
		sum += e
	}
	if sum < 3 {
		t.Errorf("8 parallel runs expired %d orders in total, want at least these 3", sum)
	}
	want := strconv.Itoa(atoi(before) + 6)
	if stock() != want {
		t.Errorf("stock after parallel runs %s, want %s", stock(), want)
	}
	for _, id := range racing {
		if status(id) != domain.OrderStatusCancelled || restocks(id) != "1" {
			t.Errorf("order %d: %s, restocks %s", id, status(id), restocks(id))
		}
	}

	// Expiry against staff accepting, repeated: exactly one side wins and
	// stock is consistent with the winner.
	for round := 0; round < 10; round++ {
		id := place(50 * time.Hour)
		before := atoi(stock())
		var acceptErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, acceptErr = repo.Transition(ctx, ws.ID, id, PickupAction{Action: "accept", Version: 0, EventKey: fmt.Sprintf("race-%s-%d", suffix, id), EstimateMinutes: 10, Actor: actor})
		}()
		go func() {
			defer wg.Done()
			if _, err := repo.ExpireUnaccepted(ctx, time.Now(), 0, 0); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		switch status(id) {
		case domain.OrderStatusCancelled:
			if acceptErr == nil || stock() != strconv.Itoa(before+2) || restocks(id) != "1" {
				t.Errorf("round %d: expiry won but accept err %v, stock %s (was %d), restocks %s", round, acceptErr, stock(), before, restocks(id))
			}
		case domain.OrderStatusOpen:
			if acceptErr != nil || stock() != strconv.Itoa(before) || restocks(id) != "0" {
				t.Errorf("round %d: accept won but err %v, stock %s (was %d), restocks %s", round, acceptErr, stock(), before, restocks(id))
			}
		default:
			t.Errorf("round %d: status %s", round, status(id))
		}
	}
}

func atoi(s string) int { v, _ := strconv.Atoi(s); return v }

// #1520: an order booked for a later pickup time waits for that time, however
// long ago it was placed, and expires as usual once the time has ended.
func TestExpireWaitsForTheBookedPickupTime(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "booked-"+suffix+"@example.test")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "booked-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Booked", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 100, 'active', true, true, 5) RETURNING id`, ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	n := 0
	// place makes an order placed 72 hours ago; a non-zero end books a
	// half-hour pickup time that ends then.
	place := func(end time.Time) int {
		t.Helper()
		n++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("booked-guest-order-token-%s-%03d", suffix, n), ExpectedCents: 1000, UnitPrices: []int64{500},
			Items: []domain.OrderItem{{ProductID: tea, Quantity: 2}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE orders SET created_at = $2 WHERE id = $1`, o.ID, now.Add(-72*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if !end.IsZero() {
			if _, err := pool.Exec(ctx, `INSERT INTO pickup_order_slots (order_id, workspace_id, slot_start, slot_end) VALUES ($1, $2, $3, $4)`,
				o.ID, ws.ID, end.Add(-30*time.Minute), end); err != nil {
				t.Fatal(err)
			}
		}
		return o.ID
	}
	later, inProgress, passed, unbooked := place(now.Add(48*time.Hour)), place(now.Add(10*time.Minute)), place(now.Add(-time.Minute)), place(time.Time{})
	repo := NewPickupWorkflowRepository(New(pool))
	check := func(when string, at time.Time, stock int, want map[int]string) {
		t.Helper()
		if _, err := repo.ExpireUnaccepted(ctx, at, 0, 0); err != nil {
			t.Fatal(err)
		}
		for id, w := range want {
			var got string
			if err := pool.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != w {
				t.Errorf("%s: order %d is %s, want %s", when, id, got, w)
			}
		}
		var got int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, tea).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != stock {
			t.Errorf("%s: stock %d, want %d", when, got, stock)
		}
	}
	open, cancelled := domain.OrderStatusOpen, domain.OrderStatusCancelled
	check("now", now, 96, map[int]string{later: open, inProgress: open, passed: cancelled, unbooked: cancelled})
	check("after the last booked time", now.Add(49*time.Hour), 100, map[int]string{later: cancelled, inProgress: cancelled})
}
