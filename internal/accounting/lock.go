package accounting

// Closing the books (#587): a business has one lock date. A journal dated
// on or before it cannot post, so a month the owner or their accountant
// has reported does not move. PostEntry enforces it inside the posting
// transaction, so every writer is covered. The date moves only through
// CloseBooks and ReopenBooks, which are owner-only and write an event row
// (who, when, from, to, why) in the same transaction.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Lock errors.
var (
	// ErrPeriodClosed is what PostEntry returns for a journal dated in a
	// closed period. The error is a *PeriodClosedError.
	ErrPeriodClosed = errors.New("accounting: books are closed for that date")
	// ErrLockNotOwner: only the business owner closes or reopens the books.
	ErrLockNotOwner = errors.New("accounting: only the business owner can close or reopen the books")
	// ErrLockDirection: closing moves the lock date later, reopening earlier.
	ErrLockDirection = errors.New("accounting: closing must move the lock date later; reopening, earlier")
	// ErrLockReason: reopening needs a reason of 1 to 500 characters.
	ErrLockReason = errors.New("accounting: reopening needs a reason of up to 500 characters")
	// ErrLockDate: not a usable lock date.
	ErrLockDate = errors.New("accounting: not a usable lock date")
)

// PeriodClosedError says which date the books are closed through. Its
// message is written for the person who hit it.
type PeriodClosedError struct {
	ClosedThrough time.Time
	Posting       time.Time
}

func (e *PeriodClosedError) Error() string {
	return fmt.Sprintf("Books are closed through %s; choose a later date or ask the owner to reopen.",
		e.ClosedThrough.Format("2 Jan 2006"))
}

// Is makes errors.Is(err, ErrPeriodClosed) true.
func (e *PeriodClosedError) Is(target error) bool { return target == ErrPeriodClosed }

// lockKey is the advisory-lock key serializing posting with closing for
// one business. Postings share it; closing and reopening take it
// exclusively, so a posting racing a close either commits first (and is
// before the close) or sees the new date and is refused. An advisory lock
// also covers a business that has no lock row yet.
const lockKey = `hashtextextended('books-period:' || $1::bigint::text, 0)`

// checkPeriod refuses a posting dated on or before the lock date. Call it
// in the posting transaction, only for a journal that is really new (a
// replay of an event posted earlier writes nothing and is not refused).
func checkPeriod(ctx context.Context, tx pgx.Tx, workspaceID int64, day time.Time) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(`+lockKey+`)`, workspaceID); err != nil {
		return fmt.Errorf("period lock: %w", err)
	}
	var through time.Time
	err := tx.QueryRow(ctx, `SELECT closed_through FROM accounting_period_locks WHERE workspace_id = $1`, workspaceID).Scan(&through)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("period lock: %w", err)
	}
	if !day.After(calendarDay(through)) {
		return &PeriodClosedError{ClosedThrough: calendarDay(through), Posting: day}
	}
	return nil
}

// CheckPeriod refuses a dated record outside the journals (a Ledger page
// entry, #1486) on or before the lock date, with a *PeriodClosedError. Call
// it in the transaction that adds or removes the record: it holds the lock
// closing waits for until that transaction ends.
func CheckPeriod(ctx context.Context, tx pgx.Tx, workspaceID int64, day time.Time) error {
	return checkPeriod(ctx, tx, workspaceID, calendarDay(day))
}

// LockedThrough returns the date the books are closed through, and false
// when nothing is closed.
func LockedThrough(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, workspaceID int64) (time.Time, bool, error) {
	var through time.Time
	err := db.QueryRow(ctx, `SELECT closed_through FROM accounting_period_locks WHERE workspace_id = $1`, workspaceID).Scan(&through)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return calendarDay(through), true, nil
}

// lockChange runs a lock change as the owner, under the exclusive lock.
func lockChange(ctx context.Context, db DB, workspaceID, userID int64, fn func(tx pgx.Tx, current time.Time, closed bool) error) error {
	if workspaceID <= 0 || userID <= 0 {
		return ErrLockNotOwner
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := ownerOnly(ctx, tx, workspaceID, userID); err != nil {
		if errors.Is(err, ErrNotOwner) {
			return ErrLockNotOwner
		}
		return err
	}
	// Sales lock the workspace first. Rows written below point at it, so take
	// it before the period lock, or this and a sale can each wait for the other (#1544).
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+lockKey+`)`, workspaceID); err != nil {
		return fmt.Errorf("period lock: %w", err)
	}
	var current time.Time
	closed := true
	err = tx.QueryRow(ctx, `SELECT closed_through FROM accounting_period_locks WHERE workspace_id = $1`, workspaceID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		closed, err = false, nil
	}
	if err != nil {
		return err
	}
	if err := fn(tx, calendarDay(current), closed); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CloseBooks closes the books through a date (the whole calendar day is
// closed): the owner only, and only later than the current lock date.
func CloseBooks(ctx context.Context, db DB, workspaceID, userID int64, through time.Time) error {
	if through.IsZero() || through.Year() < minYear || through.Year() > maxYear {
		return ErrLockDate
	}
	through = calendarDay(through)
	return lockChange(ctx, db, workspaceID, userID, func(tx pgx.Tx, current time.Time, closed bool) error {
		if closed && !through.After(current) {
			return ErrLockDirection
		}
		if _, err := tx.Exec(ctx, `INSERT INTO accounting_period_locks (workspace_id, closed_through, updated_by, updated_at)
			VALUES ($1, $2, $3, NOW())
			ON CONFLICT (workspace_id) DO UPDATE SET closed_through = EXCLUDED.closed_through, updated_by = EXCLUDED.updated_by, updated_at = NOW()`,
			workspaceID, through, userID); err != nil {
			return err
		}
		var prev any
		if closed {
			prev = current
		}
		_, err := tx.Exec(ctx, `INSERT INTO accounting_period_lock_events (workspace_id, action, previous_through, new_through, actor_user_id)
			VALUES ($1, 'close', $2, $3, $4)`, workspaceID, prev, through, userID)
		return err
	})
}

// ReopenBooks reopens the books: the owner only, with a reason. through is
// the new lock date and must be earlier than the current one; the zero
// time opens every period. Nothing is closed when this returns
// ErrLockDirection (the books were not closed that far).
func ReopenBooks(ctx context.Context, db DB, workspaceID, userID int64, through time.Time, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > 500 {
		return ErrLockReason
	}
	if !through.IsZero() && (through.Year() < minYear || through.Year() > maxYear) {
		return ErrLockDate
	}
	return lockChange(ctx, db, workspaceID, userID, func(tx pgx.Tx, current time.Time, closed bool) error {
		if !closed {
			return ErrLockDirection
		}
		var next any
		if !through.IsZero() {
			through = calendarDay(through)
			if !through.Before(current) {
				return ErrLockDirection
			}
			next = through
			if _, err := tx.Exec(ctx, `UPDATE accounting_period_locks SET closed_through = $2, updated_by = $3, updated_at = NOW() WHERE workspace_id = $1`,
				workspaceID, through, userID); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `DELETE FROM accounting_period_locks WHERE workspace_id = $1`, workspaceID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO accounting_period_lock_events (workspace_id, action, previous_through, new_through, reason, actor_user_id)
			VALUES ($1, 'reopen', $2, $3, $4, $5)`, workspaceID, current, next, reason, userID)
		return err
	})
}

// LockEvent is one close or reopen, for the history on the page.
type LockEvent struct {
	Action          string
	PreviousThrough *time.Time
	NewThrough      *time.Time
	Reason          string
	ActorUserID     int64
	At              time.Time
}

// LockHistory lists a business's closes and reopens, newest first.
func LockHistory(ctx context.Context, q Querier, workspaceID int64, limit int) ([]LockEvent, error) {
	rows, err := q.Query(ctx, `SELECT action, previous_through, new_through, reason, actor_user_id, created_at
		FROM accounting_period_lock_events WHERE workspace_id = $1 ORDER BY id DESC LIMIT $2`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LockEvent, error) {
		var e LockEvent
		err := r.Scan(&e.Action, &e.PreviousThrough, &e.NewThrough, &e.Reason, &e.ActorUserID, &e.At)
		return e, err
	})
}
