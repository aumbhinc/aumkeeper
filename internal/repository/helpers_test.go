package repository

import (
	"context"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newWorkspace creates a user and a workspace they own.
func newWorkspace(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email string) domain.Workspace {
	t.Helper()
	accounts := NewAccountRepository(New(pool))
	u, err := accounts.UpsertUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: email})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}
