package repository

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The scheduled expiry only touches orders placed after go-live, is capped
// per run, marks system expiry in a dedicated column, and leaves invoiced
// orders alone (#527).
func TestExpireUnacceptedGoLiveAndCap(t *testing.T) {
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
	email := "golive-" + suffix + "@example.test"
	ws := newWorkspace(t, ctx, pool, email)
	var actor domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&actor.ID, &actor.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "golive-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "GoLive", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 5, 100, 'active', true, true, 5) RETURNING id`, ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	n := 0
	// place creates an order and backdates it to the given age.
	place := func(age time.Duration) int {
		t.Helper()
		n++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
			Token: fmt.Sprintf("golive-guest-order-token-%s-%03d", suffix, n), ExpectedCents: 1000, UnitPrices: []int64{500},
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
	mails := func(id int) string {
		return one(`SELECT count(*)::text FROM pickup_notifications WHERE order_id = $1 AND event = $2`, id, PickupEventCancelled)
	}
	repo := NewPickupWorkflowRepository(New(pool))

	// The migration recorded one go-live moment, and it cannot be changed.
	if at, ok, err := repo.PickupExpiryGoLive(ctx); err != nil || !ok || at.After(time.Now()) {
		t.Fatalf("go-live: %v %v %v", at, ok, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pickup_expiry_go_live SET go_live_at = NOW()`); err == nil {
		t.Error("go-live time was changed")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM pickup_expiry_go_live`); err == nil {
		t.Error("go-live row was deleted")
	}

	// Test go-live is 60 hours ago. Orders from 59h ago onward count.
	goLive := time.Now().Add(-60 * time.Hour)
	before := place(80 * time.Hour) // placed before go-live: never expired
	invoiced := place(59*time.Hour - time.Minute)
	if _, err := pool.Exec(ctx, `INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount)
		VALUES ($1, $2, $3, CURRENT_DATE, CURRENT_DATE, 10)`, ws.ID, 91000+n, invoiced); err != nil {
		t.Fatal(err)
	}
	var after []int
	for i := 0; i < 5; i++ {
		after = append(after, place(59*time.Hour-time.Duration(i+2)*time.Minute)) // oldest first is index 0
	}
	fresh := place(time.Hour)

	// Cap: two per run, the two oldest after go-live; the run says it was capped.
	res, err := repo.ExpireUnacceptedWith(ctx, ExpireOptions{Now: time.Now(), GoLive: goLive, MaxPerRun: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Expired != 2 || !res.Capped {
		t.Fatalf("capped run: %+v", res)
	}
	cancelled := 0
	for _, id := range after {
		if status(id) == domain.OrderStatusCancelled {
			cancelled++
		}
	}
	if cancelled != 2 {
		t.Fatalf("%d of my orders cancelled by a run capped at 2", cancelled)
	}

	// Further runs finish the rest, once each: stock back once, one email.
	for i := 0; i < 3; i++ {
		if _, err := repo.ExpireUnacceptedWith(ctx, ExpireOptions{Now: time.Now(), GoLive: goLive, MaxPerRun: 2}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range after {
		if status(id) != domain.OrderStatusCancelled || restocks(id) != "1" || mails(id) != "1" {
			t.Errorf("order %d: %s, restocks %s, emails %s", id, status(id), restocks(id), mails(id))
		}
		if one(`SELECT (expired_by_system_at IS NOT NULL)::text FROM pickup_workflows WHERE order_id = $1`, id) != "true" {
			t.Errorf("order %d not marked expired by the system", id)
		}
		m, err := loadPickupMail(ctx, pool, atoi(one(`SELECT id::text FROM pickup_notifications WHERE order_id = $1 AND event = $2`, id, PickupEventCancelled)))
		if err != nil || !m.Expired {
			t.Errorf("order %d email is not the timed-out one: %v", id, err)
		}
	}
	for name, id := range map[string]int{"before go-live": before, "invoiced": invoiced, "fresh": fresh} {
		if status(id) != domain.OrderStatusOpen || restocks(id) != "0" || mails(id) != "0" {
			t.Errorf("%s order touched: %s, restocks %s, emails %s", name, status(id), restocks(id), mails(id))
		}
	}
	// A repeat changes nothing.
	if _, err := repo.ExpireUnacceptedWith(ctx, ExpireOptions{Now: time.Now(), GoLive: goLive}); err != nil {
		t.Fatal(err)
	}
	for _, id := range after {
		if restocks(id) != "1" || mails(id) != "1" {
			t.Errorf("repeat run: order %d restocks %s, emails %s", id, restocks(id), mails(id))
		}
	}

	// A staff decline that copies the expiry key prefix is not "expired by
	// the system": the customer gets the ordinary cancellation email.
	forged := place(time.Hour)
	if _, err := repo.Transition(ctx, ws.ID, forged, PickupAction{Action: "decline", Version: 0, Reason: "Sold out",
		EventKey: fmt.Sprintf("%s%d", ExpireEventKeyPrefix, forged), Actor: actor}); err != nil {
		t.Fatal(err)
	}
	if one(`SELECT (expired_by_system_at IS NULL)::text FROM pickup_workflows WHERE order_id = $1`, forged) != "true" {
		t.Error("a staff decline with the expiry key prefix was marked as system expiry")
	}
	m, err := loadPickupMail(ctx, pool, atoi(one(`SELECT id::text FROM pickup_notifications WHERE order_id = $1 AND event = $2`, forged, PickupEventCancelled)))
	if err != nil || m.Expired {
		t.Errorf("forged key changed the email: expired=%v err=%v", m.Expired, err)
	}
}
