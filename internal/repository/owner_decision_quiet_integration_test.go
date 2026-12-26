package repository

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOwnerDecisionStaysDecided(t *testing.T) {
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
	repo := NewOwnerDecisionRepository(New(pool))
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T, email string) (ws, actor int) {
		t.Helper()
		ws = newWorkspace(t, ctx, pool, email).ID
		if err := pool.QueryRow(ctx, "SELECT user_id FROM workspace_members WHERE workspace_id=$1 AND role='owner'", ws).Scan(&actor); err != nil {
			t.Fatal(err)
		}
		return ws, actor
	}
	overdueTask := func(t *testing.T, ws int) {
		t.Helper()
		exec(t, "INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Review stock', CURRENT_DATE - 3)", ws)
	}
	// pending refreshes and returns the IDs waiting for the owner.
	pending := func(t *testing.T, ws, actor int) []string {
		t.Helper()
		if err := repo.Refresh(ctx, ws); err != nil {
			t.Fatal(err)
		}
		rows, err := repo.List(ctx, ws, actor)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range rows {
			if r.Status == "pending" {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}
	one := func(t *testing.T, ws, actor int) string {
		t.Helper()
		ids := pending(t, ws, actor)
		if len(ids) != 1 {
			t.Fatalf("pending = %v, want one", ids)
		}
		return ids[0]
	}
	// age moves a decision into the past: its ID gets an earlier business
	// date (so today's ID is new again) and decided_at moves back by ago.
	age := func(t *testing.T, ws int, id string, ago time.Duration) string {
		t.Helper()
		suffix := id[len(id)-25:] // -digest
		day, err := time.Parse(time.DateOnly, id[len(id)-35:len(id)-25])
		if err != nil {
			t.Fatal(err)
		}
		old := id[:len(id)-35] + day.AddDate(0, 0, -max(1, int(ago/(24*time.Hour)))).Format(time.DateOnly) + suffix
		exec(t, `INSERT INTO owner_decisions (workspace_id, id, kind, summary, status, expires_at)
			SELECT workspace_id, $3, kind, summary, status, expires_at FROM owner_decisions WHERE workspace_id=$1 AND id=$2`, ws, id, old)
		exec(t, `UPDATE owner_decision_audit SET decision_id=$3, decided_at=decided_at - make_interval(secs => $4)
			WHERE workspace_id=$1 AND decision_id=$2`, ws, id, old, ago.Seconds())
		exec(t, "DELETE FROM owner_decisions WHERE workspace_id=$1 AND id=$2", ws, id)
		return old
	}
	reset := func(t *testing.T) {
		t.Helper()
		exec(t, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE")
	}

	for _, status := range []string{"rejected", "approved"} {
		t.Run(status, func(t *testing.T) {
			reset(t)
			ws, actor := setup(t, "quiet@example.test")
			overdueTask(t, ws)
			id := one(t, ws, actor)
			if err := repo.Decide(ctx, ws, actor, id, status, "seen it"); err != nil {
				t.Fatal(err)
			}
			// Next business day, including a 23:59 decision seen at 00:05.
			old := age(t, ws, id, 6*time.Minute)
			if ids := pending(t, ws, actor); len(ids) != 0 {
				t.Fatalf("asked again the next day: %v", ids)
			}
			old = age(t, ws, old, 7*24*time.Hour-time.Hour)
			if ids := pending(t, ws, actor); len(ids) != 0 {
				t.Fatalf("asked again inside the period: %v", ids)
			}
			age(t, ws, old, 2*time.Hour)
			one(t, ws, actor)
			// The decided row keeps its history.
			var history int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM owner_decisions d JOIN owner_decision_audit a
				ON a.workspace_id=d.workspace_id AND a.decision_id=d.id
				WHERE d.workspace_id=$1 AND d.status=$2 AND a.to_status=$2 AND a.reason='seen it'`, ws, status).Scan(&history); err != nil || history != 1 {
				t.Fatalf("history rows = %d, %v", history, err)
			}
		})
	}

	t.Run("changed facts, pending copy and other workspaces", func(t *testing.T) {
		reset(t)
		ws, actor := setup(t, "quiet-a@example.test")
		other, otherActor := setup(t, "quiet-b@example.test")
		overdueTask(t, ws)
		overdueTask(t, other)
		id := one(t, ws, actor)
		if err := repo.Decide(ctx, ws, actor, id, "rejected", "seen it"); err != nil {
			t.Fatal(err)
		}
		one(t, other, otherActor) // same facts, another business
		age(t, ws, id, time.Minute)
		// A new day's copy already waiting when the older one was decided.
		exec(t, `INSERT INTO owner_decisions (workspace_id, id, kind, summary, expires_at)
			SELECT workspace_id, $2, kind, summary, NOW() + interval '1 day' FROM owner_decisions WHERE workspace_id=$1`, ws, id)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := repo.Refresh(ctx, ws); err != nil {
					t.Errorf("refresh: %v", err)
				}
			})
		}
		wg.Wait()
		if ids := pending(t, ws, actor); len(ids) != 0 {
			t.Fatalf("pending copy of decided facts remains: %v", ids)
		}
		overdueTask(t, ws)
		changed := one(t, ws, actor)
		if changed == id {
			t.Fatal("changed facts kept the old ID")
		}
		// Approval still revalidates against the current records.
		if err := repo.Decide(ctx, ws, actor, changed, "approved", "on it"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("long-open shifts go quiet for one day", func(t *testing.T) {
		reset(t)
		ws, actor := setup(t, "quiet-shift@example.test")
		var staff int
		if err := pool.QueryRow(ctx, "INSERT INTO staff (workspace_id, first_name, last_name, job_role, email) VALUES ($1, 'Sam', 'Lee', 'Clerk', 'sam@example.test') RETURNING id", ws).Scan(&staff); err != nil {
			t.Fatal(err)
		}
		exec(t, "INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, NOW() - interval '13 hours')", staff)
		id := one(t, ws, actor)
		if err := repo.Decide(ctx, ws, actor, id, "approved", "checking"); err != nil {
			t.Fatal(err)
		}
		old := age(t, ws, id, 23*time.Hour)
		if ids := pending(t, ws, actor); len(ids) != 0 {
			t.Fatalf("asked again inside a day: %v", ids)
		}
		age(t, ws, old, 2*time.Hour)
		one(t, ws, actor)
	})
}

// One product low and turned down, then another one while the first is back:
// still "1 product", but a new question.
func TestOwnerDecisionAsksAboutAnotherProduct(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "another-product@example.test").ID
	var actor int
	if err := pool.QueryRow(ctx, "SELECT user_id FROM workspace_members WHERE workspace_id=$1", ws).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, 'gum', 'Gum', 0), ($1, 'cola', 'Cola', 9)`, ws)
	// Both were counted once, so a 0 is a real 0 (#1650).
	exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason)
		SELECT workspace_id, id, 9, 9, 'opening' FROM products WHERE workspace_id = $1`, ws)
	repo := NewOwnerDecisionRepository(New(pool))
	pending := func() []OwnerDecisionRow {
		t.Helper()
		if err := repo.Refresh(ctx, ws); err != nil {
			t.Fatal(err)
		}
		rows, err := repo.List(ctx, ws, actor)
		if err != nil {
			t.Fatal(err)
		}
		var out []OwnerDecisionRow
		for _, r := range rows {
			if r.Status == "pending" {
				out = append(out, r)
			}
		}
		return out
	}
	first := pending()
	if len(first) != 1 {
		t.Fatalf("%+v", first)
	}
	if err := repo.Decide(ctx, ws, actor, first[0].ID, "rejected", "discontinued"); err != nil {
		t.Fatal(err)
	}
	if got := pending(); len(got) != 0 {
		t.Fatalf("asked again about the same product: %+v", got)
	}
	exec(`UPDATE products SET stock_quantity = 9 - stock_quantity WHERE workspace_id = $1`, ws)
	second := pending()
	if len(second) != 1 || second[0].Summary != first[0].Summary {
		t.Fatalf("the best seller ran out and nobody was told: %+v", second)
	}
	if err := repo.Decide(ctx, ws, actor, second[0].ID, "approved", "ordering"); err != nil {
		t.Errorf("it can't be approved: %v", err)
	}
}
