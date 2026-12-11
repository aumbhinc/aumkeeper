package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestChecklistRepositoryIntegration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	// A session time zone far from UTC must not shift the business day.
	cfg.ConnConfig.RuntimeParams["timezone"] = "Pacific/Kiritimati"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE checklist_ticks, checklist_items, checklists, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repo := NewChecklistRepository(New(pool))
	ws := newWorkspace(t, ctx, pool, "cl@example.com")
	other := newWorkspace(t, ctx, pool, "cl-other@example.com")
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	tomorrow := today.AddDate(0, 0, 1)

	id, err := repo.Save(ctx, ws.ID, 0, "Opening", []string{"Lights on", "Count drawer", "Open sign"})
	if err != nil {
		t.Fatal(err)
	}
	lists, err := repo.ForDay(ctx, ws.ID, today)
	if err != nil || len(lists) != 1 || len(lists[0].Items) != 3 || lists[0].Items[1].Title != "Count drawer" {
		t.Fatalf("for day: %+v %v", lists, err)
	}
	drawer := lists[0].Items[1].ID

	// Tick, with who did it; ticking again keeps the first person.
	if err := repo.SetTick(ctx, ws.ID, drawer, today, true, 0, "Maya"); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetTick(ctx, ws.ID, drawer, today, true, 0, "Sam"); err != nil {
		t.Fatal(err)
	}
	lists, _ = repo.ForDay(ctx, ws.ID, today)
	if it := lists[0].Items[1]; !it.Done || it.DoneBy != "Maya" || it.DoneAt.IsZero() || lists[0].DoneCount() != 1 {
		t.Fatalf("tick today: %+v", it)
	}
	// A new day starts fresh.
	if lists, _ := repo.ForDay(ctx, ws.ID, tomorrow); lists[0].DoneCount() != 0 {
		t.Fatal("tomorrow should start with nothing ticked")
	}

	// Editing keeps unchanged items and their ticks, adds new ones, and
	// archives removed ones.
	if _, err := repo.Save(ctx, ws.ID, id, "Opening shift", []string{"Count drawer", "Wipe counter"}); err != nil {
		t.Fatal(err)
	}
	lists, _ = repo.ForDay(ctx, ws.ID, today)
	if c := lists[0]; c.Name != "Opening shift" || len(c.Items) != 2 || c.Items[0].ID != drawer || !c.Items[0].Done || c.Items[1].Title != "Wipe counter" {
		t.Fatalf("after edit: %+v", c)
	}
	var archived int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM checklist_items WHERE checklist_id = $1 AND archived`, id).Scan(&archived); err != nil || archived != 2 {
		t.Fatalf("archived items: %d %v", archived, err)
	}

	// Untick.
	if err := repo.SetTick(ctx, ws.ID, drawer, today, false, 0, ""); err != nil {
		t.Fatal(err)
	}
	if lists, _ := repo.ForDay(ctx, ws.ID, today); lists[0].Items[0].Done {
		t.Fatal("untick should clear today's tick")
	}

	// Another business sees nothing and can change nothing.
	if lists, err := repo.ForDay(ctx, other.ID, today); err != nil || len(lists) != 0 {
		t.Fatalf("other workspace sees %d lists (%v)", len(lists), err)
	}
	if err := repo.SetTick(ctx, other.ID, drawer, today, true, 0, "Intruder"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace tick: %v", err)
	}
	if _, err := repo.Save(ctx, other.ID, id, "Mine now", []string{"x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace save: %v", err)
	}
	if err := repo.Archive(ctx, other.ID, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace archive: %v", err)
	}

	// Archived lists disappear, and their items can no longer be ticked.
	if n, _ := repo.Count(ctx, ws.ID); n != 1 {
		t.Fatalf("count = %d", n)
	}
	if err := repo.Archive(ctx, ws.ID, id); err != nil {
		t.Fatal(err)
	}
	if lists, _ := repo.ForDay(ctx, ws.ID, today); len(lists) != 0 {
		t.Fatal("archived list still shown")
	}
	if err := repo.SetTick(ctx, ws.ID, drawer, today, true, 0, "Maya"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tick on archived list: %v", err)
	}
	if n, _ := repo.Count(ctx, ws.ID); n != 0 {
		t.Fatalf("count after archive = %d", n)
	}
}
