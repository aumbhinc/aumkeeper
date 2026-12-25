package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// Every path that puts a product in front of customers records, once, when
// the business first went online (#1671).
func TestEveryWayOnlineRecordsTheFirstTimeOnce(t *testing.T) {
	trackFrom(t, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	f := newPOSFixture(t, "went-online")
	ctx := context.Background()
	run := time.Now().UnixNano()
	business := func(tag string) (int, domain.Product) {
		t.Helper()
		ws := newWorkspace(t, ctx, f.pool, fmt.Sprintf("went-%s-%d@example.test", tag, run))
		return ws.ID, f.product(t, ws, "TEA-"+tag, 5, 1)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	store := func(ws int, enabled bool) {
		t.Helper()
		exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1, $2, 'Shop', $3)`,
			ws, fmt.Sprintf("went-%d-%d", ws, run%1_000_000), enabled)
	}
	recorded := func(ws int) *time.Time {
		t.Helper()
		var at *time.Time
		var n int
		if err := f.pool.QueryRow(ctx, `SELECT count(*), min(occurred_at) FROM growth_conversion_events
			WHERE workspace_id = $1 AND event_type = 'went_online'`, ws).Scan(&n, &at); err != nil {
			t.Fatal(err)
		}
		if n > 1 {
			t.Fatalf("workspace %d recorded %d times", ws, n)
		}
		return at
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	publish := OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}

	// One product published while the store is off: not online yet. Turning
	// the store on is what puts it there.
	single, p := business("single")
	untouched, _ := business("untouched")
	store(single, false)
	check(SaveOnlinePublishing(ctx, f.pool, single, p.ID, publish))
	if recorded(single) != nil {
		t.Fatal("a hidden store is not online")
	}
	check(SetStorefrontLive(ctx, f.pool, single, true))
	first := recorded(single)
	if first == nil {
		t.Fatal("switching the store on did not record it")
	}
	check(SetStorefrontLive(ctx, f.pool, single, false))
	check(SetStorefrontLive(ctx, f.pool, single, true))
	check(SaveOnlinePublishing(ctx, f.pool, single, p.ID, publish))
	if again := recorded(single); !again.Equal(*first) {
		t.Errorf("first time moved from %v to %v", first, again)
	}

	// The product page, with the store already on.
	page, p := business("page")
	store(page, true)
	check(SaveOnlinePublishing(ctx, f.pool, page, p.ID, publish))
	if recorded(page) == nil {
		t.Error("product page publishing was not recorded")
	}

	bulk := map[string]func(ws int, p domain.Product) (BulkPublish, error){
		"catalog": func(ws int, _ domain.Product) (BulkPublish, error) { return PublishCatalog(ctx, f.pool, ws) },
		"category": func(ws int, p domain.Product) (BulkPublish, error) {
			return PublishCategory(ctx, f.pool, ws, p.Category)
		},
		"chosen": func(ws int, p domain.Product) (BulkPublish, error) {
			return PublishProducts(ctx, f.pool, ws, []int{p.ID})
		},
	}
	for tag, run := range bulk {
		ws, p := business(tag)
		store(ws, true)
		if res, err := run(ws, p); err != nil || res.Added != 1 {
			t.Fatalf("%s: %+v, %v", tag, res, err)
		}
		if recorded(ws) == nil {
			t.Errorf("%s publishing was not recorded", tag)
		}
	}

	goOnline, _ := business("go")
	_, err := GoOnline(ctx, f.pool, goOnline)
	check(err)
	if recorded(goOnline) == nil {
		t.Error("Go online was not recorded")
	}

	// Online before this was recorded: no later time may stand for it.
	old, p := business("old")
	store(old, true)
	exec(`UPDATE products SET online_published = true, online_price = 5, online_pickup = true WHERE id = $1`, p.ID)
	second := f.product(t, domain.Workspace{ID: old, CreatedBy: f.ws.CreatedBy}, "SECOND", 3, 1)
	check(SaveOnlinePublishing(ctx, f.pool, old, second.ID, publish))
	if recorded(old) != nil {
		t.Error("a business already online got a made-up time")
	}

	if recorded(untouched) != nil {
		t.Error("another business's publishing recorded this one")
	}
}

// trackFrom sets when went-online tracking starts for one test, so it never
// depends on today's date.
func trackFrom(t *testing.T, at time.Time) {
	t.Helper()
	was := WentOnlineTrackedFrom
	WentOnlineTrackedFrom = at
	t.Cleanup(func() { WentOnlineTrackedFrom = was })
}
