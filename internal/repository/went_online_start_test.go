package repository

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A shop from before tracking started may have been online before, so
// nothing it does now is its first time (#1671).
func TestOnlyBusinessesFromTheTrackingStartGetATime(t *testing.T) {
	trackFrom(t, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	f := newPOSFixture(t, "went-start")
	ctx := context.Background()
	run := time.Now().UnixNano()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// shop was online, with no event and no online order.
	shop := func(tag, created string) (ws, product int) {
		t.Helper()
		w := newWorkspace(t, ctx, f.pool, fmt.Sprintf("start-%s-%d@example.test", tag, run))
		p := f.product(t, w, "TEA", 5, 1)
		exec(`UPDATE workspaces SET created_at = $2::timestamptz WHERE id = $1`, w.ID, created)
		exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1, $2, 'Shop', true)`,
			w.ID, fmt.Sprintf("start-%s-%d", tag, run%1_000_000_000))
		exec(`UPDATE products SET online_published = true, online_price = 5, online_pickup = true WHERE id = $1`, p.ID)
		return w.ID, p.ID
	}
	times := func(ws int) (out []time.Time) {
		t.Helper()
		var at []time.Time
		if err := f.pool.QueryRow(ctx, `SELECT COALESCE(array_agg(occurred_at), '{}') FROM growth_conversion_events
			WHERE workspace_id = $1 AND event_type = 'went_online'`, ws).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	offOn := func(ws int) {
		t.Helper()
		for _, live := range []bool{false, true} {
			if err := SetStorefrontLive(ctx, f.pool, ws, live); err != nil {
				t.Fatal(err)
			}
		}
	}
	republish := func(ws, product int) {
		t.Helper()
		for _, p := range []OnlinePublishing{{PriceCents: 500}, {Published: true, PriceCents: 500, Pickup: true}} {
			if err := SaveOnlinePublishing(ctx, f.pool, ws, product, p); err != nil {
				t.Fatal(err)
			}
		}
	}

	switched, _ := shop("switched", "2029-12-31T23:59:59Z")
	offOn(switched)
	if got := times(switched); len(got) != 0 {
		t.Errorf("older store switched off and on got a time: %v", got)
	}
	again, product := shop("republished", "2026-10-01T00:00:00Z")
	republish(again, product)
	if got := times(again); len(got) != 0 {
		t.Errorf("older product unpublished and republished got a time: %v", got)
	}

	// From the start on: recorded once, and the first time is kept.
	fresh, _ := shop("new", "2030-01-01T00:00:00Z")
	exec(`UPDATE storefronts SET enabled = false WHERE workspace_id = $1`, fresh)
	if err := SetStorefrontLive(ctx, f.pool, fresh, true); err != nil {
		t.Fatal(err)
	}
	first := times(fresh)
	if len(first) != 1 {
		t.Fatalf("new business going online: %v", first)
	}
	offOn(fresh)
	if got := times(fresh); len(got) != 1 || !got[0].Equal(first[0]) {
		t.Errorf("first time not kept: %v, then %v", first, got)
	}
}
