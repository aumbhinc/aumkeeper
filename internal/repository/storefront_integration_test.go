package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStorefrontSettingsIntegration(t *testing.T) {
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
	a := newWorkspace(t, ctx, pool, "store-a@example.test")
	b := newWorkspace(t, ctx, pool, "store-b@example.test")
	s := Storefront{WorkspaceID: a.ID, Slug: "store-a", DisplayName: "Store A"}
	if err := SaveStorefront(ctx, pool, a.ID, s); err != nil {
		t.Fatal(err)
	}
	if _, err := PublicStorefront(ctx, pool, s.Slug); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("disabled storefront: %v", err)
	}
	s.Enabled = true
	s.DisplayName = "Updated Store A"
	s.Description = "Public description"
	s.ContactEmail = "contact@example.test"
	if err := SaveStorefront(ctx, pool, a.ID, s); err != nil {
		t.Fatal(err)
	}
	checkCode := func(candidate Storefront, code string) {
		t.Helper()
		var pgErr *pgconn.PgError
		err := SaveStorefront(ctx, pool, candidate.WorkspaceID, candidate)
		if !errors.As(err, &pgErr) || pgErr.Code != code {
			t.Fatalf("want SQLSTATE %s, got %v", code, err)
		}
	}
	duplicate := s
	duplicate.WorkspaceID = b.ID
	checkCode(duplicate, "23505")
	invalid := s
	invalid.Slug = "admin"
	checkCode(invalid, "23514")
	invalid = s
	invalid.DisplayName = strings.Repeat("x", 121)
	checkCode(invalid, "23514")
	invalid = s
	invalid.Description = strings.Repeat("x", 2001)
	checkCode(invalid, "23514")
	invalid = s
	invalid.ContactEmail = strings.Repeat("x", 255)
	checkCode(invalid, "23514")
	if err := SaveStorefront(ctx, pool, b.ID, s); err == nil {
		t.Fatal("cross-workspace write accepted")
	}
	got, err := PublicStorefront(ctx, pool, s.Slug)
	if err != nil || got != s {
		t.Fatalf("storefront changed or failed to reload: %+v, %v", got, err)
	}
}
