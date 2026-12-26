package success_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/success"
)

// An older shop, already online with no event, finishes Go online: the event
// is written for the growth page, but it is not when the shop first went
// online. A shop from after the tracking start shows its time (#1671).
func TestOlderShopShowsNoWentOnlineTime(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	trackFrom(t, time.Now().Add(-time.Hour))
	repos := repository.New(pool)
	run := time.Now().UnixNano()

	shop := func(tag string, created time.Time, live bool) (ws, user int) {
		t.Helper()
		accounts := repository.NewAccountRepository(repos)
		u, err := accounts.UpsertUser(ctx, fmt.Sprintf("older-%s-%d@example.test", tag, run))
		must(t, err)
		w, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Older " + tag})
		must(t, err)
		_, err = pool.Exec(ctx, `UPDATE workspaces SET created_at = $2 WHERE id = $1`, w.ID, created)
		must(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, enabled) VALUES ($1, $2, 'Shop', $3)`,
			w.ID, fmt.Sprintf("older-%s-%d", tag, run%1_000_000_000), live)
		must(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, price, online_price, status, online_published, online_pickup)
			VALUES ($1, 'P', 'P', 5, 5, 'active', true, true)`, w.ID)
		must(t, err)
		return w.ID, u.ID
	}
	old, owner := shop("old", time.Now().AddDate(0, 0, -90), true)
	must(t, repository.RecordWentOnline(ctx, pool, old, owner))
	fresh, _ := shop("new", time.Now().Add(-4*time.Minute), false)
	must(t, repository.SetStorefrontLive(ctx, pool, fresh, true))

	var events int
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM growth_conversion_events WHERE workspace_id = $1 AND event_type = 'went_online'`, old).Scan(&events))
	if events != 1 {
		t.Fatalf("Go online wrote %d events, want 1", events)
	}
	list, err := success.LoadAll(ctx, pool, time.Now())
	must(t, err)
	online := map[int64]string{}
	for _, c := range list {
		_, online[c.WorkspaceID], _ = c.Times()
	}
	if got := online[int64(old)]; got != "not recorded" {
		t.Errorf("older shop went online %q, want not recorded", got)
	}
	if got := online[int64(fresh)]; got != "4 min" {
		t.Errorf("new shop went online %q, want 4 min", got)
	}
}

// The weekly median reads the same event, so it leaves older shops out too.
// Fixtures in 2001, rolled back.
func TestWeeklyLeavesOlderShopsOutOfTheOnlineMedian(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	trackFrom(t, time.Date(2001, 9, 5, 0, 0, 0, 0, time.UTC))
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	// Both in the week of Monday 3 September; only the second is tracked.
	for _, b := range []struct {
		created time.Time
		took    time.Duration
	}{
		{time.Date(2001, 9, 4, 0, 0, 0, 0, time.UTC), 90 * 24 * time.Hour},
		{time.Date(2001, 9, 5, 0, 0, 0, 0, time.UTC), 3 * time.Minute},
	} {
		var ws int64
		must(t, tx.QueryRow(ctx, `INSERT INTO workspaces (name, created_at) VALUES ('W', $1) RETURNING id`, b.created).Scan(&ws))
		_, err = tx.Exec(ctx, `INSERT INTO growth_conversion_events (workspace_id, event_type, occurred_at) VALUES ($1, 'went_online', $2)`,
			ws, b.created.Add(b.took))
		must(t, err)
	}
	weeks, err := success.Weekly(ctx, tx, time.Date(2001, 9, 6, 0, 0, 0, 0, time.UTC))
	must(t, err)
	want := success.Step{Reached: 1, Timed: 1, Median: 3 * time.Minute}
	if len(weeks) != 1 || weeks[0].Online != want {
		t.Errorf("weeks: %+v, want online %+v", weeks, want)
	}
}

// trackFrom sets when went-online tracking starts for one test.
func trackFrom(t *testing.T, at time.Time) {
	t.Helper()
	was := repository.WentOnlineTrackedFrom
	repository.WentOnlineTrackedFrom = at
	t.Cleanup(func() { repository.WentOnlineTrackedFrom = was })
}
