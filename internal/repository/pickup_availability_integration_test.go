package repository

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Pickup hours, closures, cutoff and the merchant's pause are enforced
// inside order submission with a frozen clock (#523). A refused order
// leaves no order, no customer and no stock change; the pause is audited.
func TestPickupAvailabilityAtSubmission(t *testing.T) {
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
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("time zone data unavailable")
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	ws := newWorkspace(t, ctx, pool, "pickup-hours-"+suffix+"@example.test")
	var owner domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, "pickup-hours-"+suffix+"@example.test").Scan(&owner.ID, &owner.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0, time_zone = 'America/New_York' WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "hours-" + suffix
	if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Hours Shop", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 4, 50, 'active', true, true, 4) RETURNING id`, ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, ws.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	orders := `SELECT count(*) FROM orders WHERE workspace_id = $1`
	customers := `SELECT count(*) FROM customers WHERE workspace_id = $1`
	stock := `SELECT stock_quantity FROM products WHERE workspace_id = $1`
	tokens := 0
	submit := func(at string) error {
		t.Helper()
		now, err := time.ParseInLocation("2006-01-02 15:04", at, ny)
		if err != nil {
			t.Fatal(err)
		}
		tokens++
		_, err = CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
			Token: "pickup-hours-token-" + suffix + "-" + strconv.Itoa(tokens), ExpectedCents: 400, UnitPrices: []int64{400},
			Items: []domain.OrderItem{{ProductID: tea, Quantity: 1}}, Now: now,
		})
		return err
	}
	refused := func(at, reason string) {
		t.Helper()
		o, c, s := count(orders), count(customers), count(stock)
		err := submit(at)
		var unavailable *ErrPickupUnavailable
		if !errors.As(err, &unavailable) || unavailable.Availability.Reason != reason {
			t.Errorf("%s: got %v, want refused (%s)", at, err, reason)
		}
		if count(orders) != o || count(customers) != c || count(stock) != s {
			t.Errorf("%s: a refused order changed orders, customers or stock", at)
		}
	}
	placed := func(at string) {
		t.Helper()
		if err := submit(at); err != nil {
			t.Errorf("%s: %v, want an order", at, err)
		}
	}

	// No hours yet: orders at any time, as before hours existed.
	placed("2026-12-20 03:00")

	// Weekdays 9:00–17:00, last orders 15 minutes before closing, and a
	// late Friday 18:00–02:00.
	hours := []domain.PickupInterval{
		{Weekday: time.Monday, Opens: 540, Closes: 1020}, {Weekday: time.Tuesday, Opens: 540, Closes: 1020},
		{Weekday: time.Friday, Opens: 1080, Closes: 120},
	}
	if err := SavePickupSchedule(ctx, pool, ws.ID, hours, 0, 15); err != nil {
		t.Fatal(err)
	}
	refused("2026-12-14 08:59", domain.PickupReasonClosed)
	placed("2026-12-14 09:00")
	placed("2026-12-14 16:44")
	refused("2026-12-14 16:45", domain.PickupReasonCutoff)
	refused("2026-12-20 12:00", domain.PickupReasonClosed) // Sunday
	placed("2026-12-19 01:30")                             // Friday's late hours, after midnight

	// A holiday closes the day, and its overnight hours.
	if err := SetPickupClosure(ctx, pool, ws.ID, "2026-12-15", "Inventory day", false); err != nil {
		t.Fatal(err)
	}
	refused("2026-12-15 10:00", domain.PickupReasonClosure)
	if err := SetPickupClosure(ctx, pool, ws.ID, "2026-12-15", "", true); err != nil {
		t.Fatal(err)
	}
	placed("2026-12-15 10:00")

	// The pause overrides hours and is recorded once per change.
	audits := `SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND subject = 'pickup orders'`
	if err := SetPickupPaused(ctx, pool, ws.ID, owner, true); err != nil {
		t.Fatal(err)
	}
	if err := SetPickupPaused(ctx, pool, ws.ID, owner, true); err != nil {
		t.Fatal(err)
	}
	refused("2026-12-14 10:00", domain.PickupReasonPaused)
	if n := count(audits); n != 1 {
		t.Errorf("pausing twice recorded %d audit events, want 1", n)
	}
	var actor int
	var fields []string
	if err := pool.QueryRow(ctx, `SELECT actor_user_id, fields FROM audit_events WHERE workspace_id = $1 AND subject = 'pickup orders'`, ws.ID).Scan(&actor, &fields); err != nil || actor != owner.ID || len(fields) != 1 || fields[0] != "paused" {
		t.Errorf("pause audit: actor %d fields %v err %v", actor, fields, err)
	}
	if err := SetPickupPaused(ctx, pool, ws.ID, owner, false); err != nil {
		t.Fatal(err)
	}
	placed("2026-12-14 10:00")
	if n := count(audits); n != 2 {
		t.Errorf("pause and resume recorded %d audit events, want 2", n)
	}

	// Bad settings are refused and change nothing.
	for _, bad := range [][]domain.PickupInterval{{{Weekday: time.Monday, Opens: 600, Closes: 600}}, {{Weekday: 9, Opens: 0, Closes: 60}}} {
		if err := SavePickupSchedule(ctx, pool, ws.ID, bad, 0, 0); !errors.Is(err, ErrPickupSchedule) {
			t.Errorf("invalid hours %v: %v", bad, err)
		}
	}
	if err := SavePickupSchedule(ctx, pool, ws.ID, hours, 721, 0); !errors.Is(err, ErrPickupSchedule) {
		t.Errorf("prep over 720 minutes: %v", err)
	}
	if err := SetPickupClosure(ctx, pool, ws.ID, "not-a-date", "", false); !errors.Is(err, ErrPickupSchedule) {
		t.Errorf("closure without a date: %v", err)
	}
	if n := count(`SELECT count(*) FROM storefront_pickup_hours WHERE workspace_id = $1`); n != 3 {
		t.Errorf("refused saves changed the hours: %d rows", n)
	}

	// Another business's settings are untouched by this one's.
	other := newWorkspace(t, ctx, pool, "pickup-hours-other-"+suffix+"@example.test")
	if err := SavePickupSchedule(ctx, pool, other.ID, hours, 0, 0); err == nil {
		t.Error("saving hours for a business without a store should fail")
	}
}
