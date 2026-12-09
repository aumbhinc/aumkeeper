package repository

import (
	"context"
	"os"
	"testing"

	"aumkeeper/internal/domain"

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
	if err := repo.Create(ctx, domain.OwnerDecision{WorkspaceID: a.ID, ID: "risk", Kind: "stock", Summary: "Review stock"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Decide(ctx, a.ID, actorB, "risk", "approved", "foreign actor"); err == nil {
		t.Fatal("foreign actor approved decision")
	}
	if err := repo.Decide(ctx, b.ID, actorB, "risk", "approved", "foreign decision"); err == nil {
		t.Fatal("foreign workspace approved decision")
	}
	if err := repo.Decide(ctx, a.ID, actorA, "risk", "approved", "reviewed"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Decide(ctx, a.ID, actorA, "risk", "rejected", "duplicate"); err == nil {
		t.Fatal("terminal decision changed")
	}
	var status string
	var count int
	if err := pool.QueryRow(ctx, "SELECT status FROM owner_decisions WHERE workspace_id=$1 AND id='risk'", a.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM owner_decision_audit WHERE workspace_id=$1 AND decision_id='risk' AND actor_id=$2 AND to_status='approved'", a.ID, actorA).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if status != "approved" || count != 1 {
		t.Fatalf("status=%s audit count=%d", status, count)
	}
}
