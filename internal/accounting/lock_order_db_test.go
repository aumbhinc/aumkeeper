package accounting_test

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Closing the books or approving opening balances while the counter is
// selling waits its turn.
func TestBooksLockWorkspaceFirst(t *testing.T) {
	pool := booksPool(t, "books_lock_order")
	ctx := context.Background()
	a := newBook(t, pool, "shop-a")
	owner := int64(a.owner.ID)
	const period = `SELECT pg_advisory_xact_lock_shared(hashtextextended('books-period:' || $1::bigint::text, 0))`

	d, err := accounting.SaveOpening(ctx, pool, a.ws, owner, accounting.Opening{Date: openingDay,
		Assets:        []accounting.OpeningBalance{{AccountID: a.id("1110"), Cents: 1000}},
		Contributions: []accounting.OpeningBalance{{AccountID: a.id("3100"), Cents: 1000}},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	besideSale(t, pool, a.ws, period, a.ws, func() error {
		_, err := accounting.ApproveOpening(ctx, pool, a.ws, owner, d.Version)
		return err
	})
	besideSale(t, pool, a.ws, period, a.ws, func() error {
		return accounting.CloseBooks(ctx, pool, a.ws, owner, time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
	})
}

// besideSale runs write while a stand-in for a sale is half way: it holds the
// workspace row, as every sale does first, and takes its next lock only once
// write is waiting for it. Neither may fail (#1544).
func besideSale(t *testing.T, pool *pgxpool.Pool, ws int64, next string, arg any, write func() error) {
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
