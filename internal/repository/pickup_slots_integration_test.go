package repository

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Scheduled pickup (#531) against a real database, with a frozen clock in
// the store's time zone: a full time is refused, two orders for the last
// place cannot both win, past and off-grid times are refused, cancelling
// frees the place, and one store's bookings never count against another's.
func TestPickupSlotsIntegration(t *testing.T) {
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

	type shop struct {
		ws      domain.Workspace
		slug    string
		product int
	}
	newShop := func(name string) shop {
		t.Helper()
		ws := newWorkspace(t, ctx, pool, "slots-"+name+"-"+suffix+"@example.test")
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0, time_zone = 'America/New_York' WHERE id = $1`, ws.ID); err != nil {
			t.Fatal(err)
		}
		slug := "slots-" + name + "-" + suffix
		if err := SaveStorefront(ctx, pool, ws.ID, Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		var hours []domain.PickupInterval
		for d := time.Sunday; d <= time.Saturday; d++ {
			hours = append(hours, domain.PickupInterval{Weekday: d, Opens: 9 * 60, Closes: 17 * 60})
		}
		if err := SavePickupSchedule(ctx, pool, ws.ID, hours, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := SavePickupSlots(ctx, pool, ws.ID, 30, 1); err != nil {
			t.Fatal(err)
		}
		var product int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, 'TEA', 'Tea', 4, 50, 'active', true, true, 4) RETURNING id`, ws.ID).Scan(&product); err != nil {
			t.Fatal(err)
		}
		return shop{ws: ws, slug: slug, product: product}
	}
	a, b := newShop("a"), newShop("b")

	// Monday 21 Dec 2026, 08:00 in New York.
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, ny)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 21, h, m, 0, 0, ny) }
	var tokens atomic.Int64
	order := func(s shop, slot, clock time.Time) (domain.Order, error) {
		n := strconv.FormatInt(tokens.Add(1), 10)
		return CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: s.ws.ID, Slug: s.slug, Name: "Ana Lee", Email: "ana" + n + "-" + suffix + "@example.test", Phone: "555-0100",
			Token: strings.Repeat("t", 32) + suffix + "-" + n, ExpectedCents: 400, UnitPrices: []int64{400},
			Items: []domain.OrderItem{{ProductID: s.product, Quantity: 1}}, Now: clock, SlotStart: slot,
		})
	}
	orders := func(s shop) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE workspace_id = $1`, s.ws.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	stock := func(s shop) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, s.product).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	offered := func(s shop, clock time.Time, want time.Time) bool {
		t.Helper()
		store, err := PublicStorefront(ctx, pool, s.slug)
		if err != nil {
			t.Fatal(err)
		}
		open, _, err := OpenPickupSlots(ctx, pool, store, clock)
		if err != nil {
			t.Fatal(err)
		}
		for _, sl := range open {
			if sl.Start.Equal(want) {
				return true
			}
		}
		return false
	}

	// A time is required once the store schedules pickup.
	if _, err := order(a, time.Time{}, now); !errors.Is(err, ErrPickupSlotRequired) {
		t.Fatalf("no time: got %v, want ErrPickupSlotRequired", err)
	}
	if orders(a) != 0 || stock(a) != 50 {
		t.Fatal("a refused order must leave no order and no stock change")
	}

	// A place in a time open now: stored on the order, in store time.
	if !offered(a, now, at(10, 0)) {
		t.Fatal("10:00 should be offered at 08:00")
	}
	o, err := order(a, at(10, 0), now)
	if err != nil {
		t.Fatalf("book 10:00: %v", err)
	}
	if o.PickupSlot == nil || !o.PickupSlot.Start.Equal(at(10, 0)) || !o.PickupSlot.End.Equal(at(10, 30)) {
		t.Fatalf("order slot = %+v, want 10:00-10:30 store time", o.PickupSlot)
	}
	var stored time.Time
	var notes string
	if err := pool.QueryRow(ctx, `SELECT p.slot_start, ord.notes FROM pickup_order_slots p JOIN orders ord ON ord.id = p.order_id WHERE p.order_id = $1`, o.ID).Scan(&stored, &notes); err != nil {
		t.Fatal(err)
	}
	if !stored.Equal(at(10, 0)) || !strings.Contains(notes, "Pickup time: Monday, Dec 21, 10:00 AM – 10:30 AM (store time)") {
		t.Errorf("stored %v, notes %q", stored, notes)
	}
	if stock(a) != 49 {
		t.Errorf("stock = %d, want 49", stock(a))
	}

	// The time is full: not offered, and a direct submit is refused with
	// nothing created and no stock held.
	if offered(a, now, at(10, 0)) || !offered(a, now, at(10, 30)) {
		t.Error("10:00 is full and 10:30 is open")
	}
	if _, err := order(a, at(10, 0), now); !errors.Is(err, ErrPickupSlotTaken) {
		t.Fatalf("full time: got %v, want ErrPickupSlotTaken", err)
	}
	if orders(a) != 1 || stock(a) != 49 {
		t.Errorf("a refused order left %d orders, stock %d", orders(a), stock(a))
	}

	// Past, off-grid and closed times are refused. At 10:10 the 10:00 time
	// has started; 10:15 is not on the 30 minute grid; 07:30 is before opening.
	late := at(10, 10)
	for name, slot := range map[string]time.Time{"past": at(10, 0), "off the grid": at(11, 15), "before opening": at(7, 30), "after closing": at(17, 0)} {
		clock := now
		if name == "past" {
			clock = late
		}
		if _, err := order(a, slot, clock); !errors.Is(err, ErrPickupSlotTaken) {
			t.Errorf("%s: got %v, want ErrPickupSlotTaken", name, err)
		}
	}
	if offered(a, late, at(10, 0)) {
		t.Error("a time that has started is still offered")
	}

	// Cancelling the order gives its place back, once.
	if _, err := pool.Exec(ctx, `UPDATE orders SET status = 'cancelled' WHERE id = $1`, o.ID); err != nil {
		t.Fatal(err)
	}
	if !offered(a, now, at(10, 0)) {
		t.Error("a cancelled order should free its time")
	}
	if _, err := order(a, at(10, 0), now); err != nil {
		t.Fatalf("rebook freed time: %v", err)
	}
	if _, err := order(a, at(10, 0), now); !errors.Is(err, ErrPickupSlotTaken) {
		t.Fatalf("second order for the freed time: got %v, want ErrPickupSlotTaken", err)
	}

	// Tenant isolation: store A's full 10:00 does not fill store B's, and
	// B's booking does not count against A.
	if !offered(b, now, at(10, 0)) {
		t.Fatal("store B's 10:00 should be open")
	}
	if _, err := order(b, at(11, 0), now); err != nil {
		t.Fatalf("store B books 11:00: %v", err)
	}
	if !offered(a, now, at(11, 0)) {
		t.Error("store B's booking took store A's 11:00")
	}
	if _, err := order(b, at(10, 0), now); err != nil {
		t.Fatalf("store B books 10:00: %v", err)
	}
	var cross int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pickup_order_slots p JOIN orders o ON o.id = p.order_id WHERE p.workspace_id <> o.workspace_id`).Scan(&cross); err != nil || cross != 0 {
		t.Errorf("slots pointing at another store's orders: %d (%v)", cross, err)
	}
	// Another store's slot settings are not changed by saving ours.
	if err := SavePickupSlots(ctx, pool, a.ws.ID, 60, 5); err != nil {
		t.Fatal(err)
	}
	if cfg, err := PickupSlotConfigFor(ctx, pool, b.ws.ID); err != nil || cfg.SlotMinutes != 30 || cfg.Capacity != 1 {
		t.Errorf("store B settings = %+v, %v", cfg, err)
	}
	if err := SavePickupSlots(ctx, pool, a.ws.ID, 30, 1); err != nil {
		t.Fatal(err)
	}

	// Two orders for the last place: exactly one wins.
	const racers = 6
	var wg sync.WaitGroup
	results := make(chan error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := order(b, at(15, 0), now)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	won, taken := 0, 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrPickupSlotTaken):
			taken++
		default:
			t.Errorf("racer: unexpected error %v", err)
		}
	}
	if won != 1 || taken != racers-1 {
		t.Errorf("last place: %d won, %d refused, want 1 and %d", won, taken, racers-1)
	}
	var held int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pickup_order_slots WHERE workspace_id = $1 AND slot_start = $2`, b.ws.ID, at(15, 0)).Scan(&held); err != nil || held != 1 {
		t.Errorf("places held at 15:00 = %d (%v), want 1", held, err)
	}

	// Settings are validated.
	for _, bad := range [][2]int{{4, 1}, {241, 1}, {30, 0}, {30, 101}, {-1, 1}} {
		if err := SavePickupSlots(ctx, pool, a.ws.ID, bad[0], bad[1]); !errors.Is(err, ErrPickupSchedule) {
			t.Errorf("SavePickupSlots(%d, %d) = %v, want ErrPickupSchedule", bad[0], bad[1], err)
		}
	}
	// Turning scheduling off lets customers order without a time.
	if err := SavePickupSlots(ctx, pool, a.ws.ID, 0, 0); err != nil {
		t.Fatal(err)
	}
	if o, err := order(a, time.Time{}, at(12, 0)); err != nil || o.PickupSlot != nil {
		t.Errorf("order with scheduling off: %+v, %v", o.PickupSlot, err)
	}
}
