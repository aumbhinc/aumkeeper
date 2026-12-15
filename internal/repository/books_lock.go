package repository

import (
	"context"
	"time"

	"aumkeeper/internal/accounting"

	"github.com/jackc/pgx/v5/pgxpool"
)

// BooksLock closes and reopens a business's books (#587). The rules live
// in the accounting package; this binds them to the pool.
type BooksLock struct{ pool *pgxpool.Pool }

func NewBooksLock(r *Repositories) *BooksLock { return &BooksLock{pool: r.DB} }

// ClosedThrough is the date the books are closed through, if any.
func (b *BooksLock) ClosedThrough(ctx context.Context, workspaceID int) (time.Time, bool, error) {
	return accounting.LockedThrough(ctx, b.pool, int64(workspaceID))
}

// Close closes the books through a date. Owner only.
func (b *BooksLock) Close(ctx context.Context, workspaceID, userID int, through time.Time) error {
	return accounting.CloseBooks(ctx, b.pool, int64(workspaceID), int64(userID), through)
}

// Reopen moves the lock date earlier (the zero time opens everything),
// with a reason. Owner only.
func (b *BooksLock) Reopen(ctx context.Context, workspaceID, userID int, through time.Time, reason string) error {
	return accounting.ReopenBooks(ctx, b.pool, int64(workspaceID), int64(userID), through, reason)
}

// History lists recent closes and reopens, newest first.
func (b *BooksLock) History(ctx context.Context, workspaceID, limit int) ([]accounting.LockEvent, error) {
	return accounting.LockHistory(ctx, b.pool, int64(workspaceID), limit)
}
