package repository

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOwnerDecisionTenantIsolation(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	a := newWorkspace(t, ctx, pool, "decision-a@example.test")
	b := newWorkspace(t, ctx, pool, "decision-b@example.test")
	var actorA, actorB int
	for ws, actor := range map[int]*int{a.ID: &actorA, b.ID: &actorB} {
		if err := pool.QueryRow(ctx, "SELECT user_id FROM workspace_members WHERE workspace_id=$1 AND role='owner'", ws).Scan(actor); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewOwnerDecisionRepository(New(pool))
	if _, err := pool.Exec(ctx, "INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Review stock', CURRENT_DATE - 3)", a.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := repo.Refresh(ctx, a.ID); err != nil {
				t.Errorf("refresh: %v", err)
			}
		})
	}
	wg.Wait()
	rows, err := repo.List(ctx, a.ID, actorA)
	if err != nil || len(rows) != 1 || rows[0].Kind != "workforce-tasks" {
		t.Fatalf("concurrent refresh generated unexpected decisions: %+v, %v", rows, err)
	}
	id := rows[0].ID
	if _, err := pool.Exec(ctx, "UPDATE tasks SET status = 'done' WHERE workspace_id = $1", a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Decide(ctx, a.ID, actorA, id, "approved", "stale"); !errors.Is(err, ErrStaleOwnerDecision) {
		t.Fatalf("approval accepted a resolved condition: %v", err)
	}
	if err := repo.Refresh(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if rows, err := repo.List(ctx, a.ID, actorA); err != nil || len(rows) != 0 {
		t.Fatalf("expired recommendation remains visible: %+v, %v", rows, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE tasks SET status = 'todo' WHERE workspace_id = $1", a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Refresh(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Decide(ctx, a.ID, actorB, id, "approved", "foreign actor"); err == nil {
		t.Fatal("foreign actor approved decision")
	}
	if err := repo.Decide(ctx, b.ID, actorB, id, "approved", "foreign decision"); err == nil {
		t.Fatal("foreign workspace approved decision")
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- repo.Decide(ctx, a.ID, actorA, id, "approved", "reviewed") }()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatalf("concurrent approvals should succeed once: %v, %v", first, second)
	}
	if err := repo.Decide(ctx, a.ID, actorA, id, "rejected", "duplicate"); err == nil {
		t.Fatal("terminal decision changed")
	}
	var status string
	var count int
	if err := pool.QueryRow(ctx, "SELECT status FROM owner_decisions WHERE workspace_id=$1 AND id=$2", a.ID, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM owner_decision_audit WHERE workspace_id=$1 AND decision_id=$3 AND actor_id=$2 AND to_status='approved'", a.ID, actorA, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if status != "approved" || count != 1 {
		t.Fatalf("status=%s audit count=%d", status, count)
	}
}
