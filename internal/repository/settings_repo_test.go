package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestSettingsRepositoryIntegration(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	repo := NewSettingsRepository(New(pool))

	got, err := repo.Get(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "a@example.com" || got.InvoiceTermsDays != 30 || got.Street != "" {
		t.Fatalf("defaults: %+v", got)
	}

	want := domain.WorkspaceSettings{
		WorkspaceID: ws.ID, Name: "Bakery", Industry: "Retail", TeamSize: "2–10",
		Street: "1 Main St", City: "Austin", State: "Texas", ZipCode: "78701",
		PhoneNumber: "555", Email: "hi@b.co", InvoiceTermsDays: 7,
	}
	if err := repo.Update(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err = repo.Get(ctx, ws.ID); err != nil || got != want {
		t.Fatalf("after update: %+v, %v", got, err)
	}
	if o, _ := repo.Get(ctx, other.ID); o.Name != "b@example.com" || o.InvoiceTermsDays != 30 {
		t.Fatalf("other workspace changed: %+v", o)
	}

	// The database rejects out-of-range terms even if validation is skipped.
	bad := want
	bad.InvoiceTermsDays = 400
	if err := repo.Update(ctx, bad); err == nil {
		t.Fatal("terms over 365 should be rejected")
	}
	if _, err := repo.Get(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing workspace get: %v", err)
	}
	want.WorkspaceID = 9999
	if err := repo.Update(ctx, want); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing workspace update: %v", err)
	}
}
