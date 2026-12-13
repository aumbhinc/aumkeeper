package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test for handoffs: runs only when TEST_DATABASE_URL points at a
// disposable database with migrations applied. Never point it at production.
func TestChecklistHandoffRepositoryIntegration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE checklist_handoffs, checklist_ticks, checklist_items, checklists, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repo := NewChecklistRepository(New(pool))
	ws := newWorkspace(t, ctx, pool, "ho@example.com")
	other := newWorkspace(t, ctx, pool, "ho-other@example.com")
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	if _, err := repo.Save(ctx, ws.ID, 0, "Closing", []string{"Count drawer", "Lock door"}); err != nil {
		t.Fatal(err)
	}
	lists, err := repo.ForDay(ctx, ws.ID, day)
	if err != nil {
		t.Fatal(err)
	}
	drawer, lock := lists[0].Items[0].ID, lists[0].Items[1].ID

	// A step that is ticked for the day cannot be handed off.
	if err := repo.SetTick(ctx, ws.ID, lock, day, true, 0, "Maya"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Handoff(ctx, ws.ID, lock, day, "Door sticks", 0, "Sam"); !errors.Is(err, ErrAlreadyDone) {
		t.Fatalf("handoff of a ticked step: %v", err)
	}

	// Another business cannot hand off this step.
	if _, err := repo.Handoff(ctx, other.ID, drawer, day, "Drawer short", 0, "Eve"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace handoff: %v", err)
	}

	created, err := repo.Handoff(ctx, ws.ID, drawer, day, "Drawer was $20 short", 0, "Sam")
	if err != nil || !created {
		t.Fatalf("handoff: %v %v", created, err)
	}
	// A retry of the same post creates nothing new.
	if created, err := repo.Handoff(ctx, ws.ID, drawer, day, "Drawer was $20 short", 0, "Sam"); err != nil || created {
		t.Fatalf("duplicate handoff: %v %v", created, err)
	}
	open, err := repo.OpenHandoffs(ctx, ws.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("open handoffs: %+v %v", open, err)
	}
	h := open[0]
	if h.ChecklistName != "Closing" || h.ItemTitle != "Count drawer" || h.Note != "Drawer was $20 short" || h.ByName != "Sam" {
		t.Fatalf("handoff context: %+v", h)
	}
	if seen, _ := repo.OpenHandoffs(ctx, other.ID); len(seen) != 0 {
		t.Fatalf("another business sees handoffs: %+v", seen)
	}

	// The checklist can be renamed; the handoff keeps the name it was made with.
	if _, err := repo.Save(ctx, ws.ID, lists[0].ID, "Closing shift", []string{"Count drawer", "Lock door"}); err != nil {
		t.Fatal(err)
	}
	if open, _ := repo.OpenHandoffs(ctx, ws.ID); open[0].ChecklistName != "Closing" {
		t.Fatalf("handoff context changed: %+v", open[0])
	}

	// Another business cannot resolve it; the owner's team can.
	if err := repo.ResolveHandoff(ctx, other.ID, h.ID, 0, "Eve"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace resolve: %v", err)
	}
	if err := repo.ResolveHandoff(ctx, ws.ID, h.ID, 0, "Maya"); err != nil {
		t.Fatal(err)
	}
	if open, _ := repo.OpenHandoffs(ctx, ws.ID); len(open) != 0 {
		t.Fatalf("resolved handoff still open: %+v", open)
	}
	var resolvedBy string
	if err := pool.QueryRow(ctx, `SELECT resolved_by_name FROM checklist_handoffs WHERE id = $1 AND resolved_at IS NOT NULL`, h.ID).Scan(&resolvedBy); err != nil || resolvedBy != "Maya" {
		t.Fatalf("resolved by: %q %v", resolvedBy, err)
	}
	if err := repo.ResolveHandoff(ctx, ws.ID, h.ID, 0, "Maya"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve twice: %v", err)
	}

	// Once resolved, the step can be handed off again on a later day.
	if created, err := repo.Handoff(ctx, ws.ID, drawer, day.AddDate(0, 0, 1), "Still short", 0, "Sam"); err != nil || !created {
		t.Fatalf("handoff after resolve: %v %v", created, err)
	}
}
