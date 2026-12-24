package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Merging a customer who is being served at the counter waits its turn.
func TestCustomerMergeLocksWorkspaceFirst(t *testing.T) {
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
	ws := newWorkspace(t, ctx, pool, "merge-lock@example.test")
	customer := func(email string) (id int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, last_name, email, status)
			VALUES ($1, 'Ana', 'Lee', $2, 'active') RETURNING id`, ws.ID, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	keep, drop := customer("ana@example.test"), customer("")
	preview, err := PreviewCustomerMerge(ctx, pool, ws.ID, keep, drop)
	if err != nil {
		t.Fatal(err)
	}
	mergeBesideSale(t, pool, int64(ws.ID), `SELECT 1 FROM customers WHERE id = $1 FOR UPDATE`, keep, func() error {
		_, err := MergeCustomers(ctx, pool, ws.ID, keep, drop, ws.CreatedBy, preview.Version)
		return err
	})
}

// mergeBesideSale runs write while a stand-in for a sale is half way: it holds the
// workspace row, as every sale does first, and takes its next lock only once
// write is waiting for it. Neither may fail (#1544).
func mergeBesideSale(t *testing.T, pool *pgxpool.Pool, ws int64, next string, arg any, write func() error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sale, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sale.Rollback(context.Background())
	var pid int
	if err := sale.QueryRow(ctx, `SELECT pg_backend_pid() FROM workspaces WHERE id = $1 FOR UPDATE`, ws).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("finished without waiting for the sale (err %v), so this proves nothing", err)
		case <-ctx.Done():
			t.Fatal("never waited for the sale")
		case <-time.After(5 * time.Millisecond):
		}
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sale.Exec(ctx, next, arg); err != nil {
		t.Errorf("the sale failed: %v", err)
	} else if err := sale.Commit(ctx); err != nil {
		t.Errorf("the sale failed: %v", err)
	}
	_ = sale.Rollback(ctx)
	if err := <-done; err != nil {
		t.Errorf("the write failed: %v", err)
	}
}
