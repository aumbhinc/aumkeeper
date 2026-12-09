package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Use only a disposable migrated database: this test truncates auth tables.
func TestAtomicSignInIntegration(t *testing.T) {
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
	repo := NewAccountRepository(New(pool))
	user, err := repo.UpsertUser(ctx, "atomic-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	link := []byte("atomic-login-link-token-hash-00001")
	collision := []byte("already-in-use-session-token-hash-1")
	fresh := []byte("new-session-token-hash-000000000001")
	if err := repo.CreateLoginToken(ctx, user.ID, link, now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateSession(ctx, user.ID, collision, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// A colliding session token must roll back consumption and verification.
	if _, err := repo.ConsumeLoginTokenAndCreateSession(ctx, link, collision, now, now.Add(time.Hour)); err == nil {
		t.Fatal("expected session collision")
	}
	var usedAt, verifiedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT used_at FROM login_tokens WHERE token_hash=$1`, link).Scan(&usedAt); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT email_verified_at FROM users WHERE id=$1`, user.ID).Scan(&verifiedAt); err != nil {
		t.Fatal(err)
	}
	if usedAt != nil || verifiedAt != nil {
		t.Fatalf("failed transaction changed link or email verification: used=%v verified=%v", usedAt, verifiedAt)
	}

	got, err := repo.ConsumeLoginTokenAndCreateSession(ctx, link, fresh, now, now.Add(time.Hour))
	if err != nil || got.ID != user.ID || got.EmailVerifiedAt == nil {
		t.Fatalf("retry after failed insert: user=%+v err=%v", got, err)
	}
	acct, err := repo.AccountBySession(ctx, fresh, now)
	if err != nil || acct.User.ID != user.ID {
		t.Fatalf("session not usable: account=%+v err=%v", acct, err)
	}
	if _, err := repo.ConsumeLoginTokenAndCreateSession(ctx, link, []byte("second-session-hash"), now, now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replayed token: got %v; want ErrNotFound", err)
	}

	expired := []byte("expired-login-link-token-hash-001")
	if err := repo.CreateLoginToken(ctx, user.ID, expired, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ConsumeLoginTokenAndCreateSession(ctx, expired, []byte("third-session-hash"), now, now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired link: got %v; want ErrNotFound", err)
	}
}
