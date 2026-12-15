package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PayPeriodLock is the first key of the advisory lock that serializes
// changes to a workspace's pay periods (#541): a shift correction, a missed
// shift and the saving of a pay run each hold it, keyed by workspace, for
// their whole transaction. It must be the first lock a transaction takes
// (before any row lock), so the lock order is always the same.
const PayPeriodLock = 541001

// ErrHoursChanged is returned when a pay run is saved after the shifts it
// was computed from have changed. Review the pay run again.
var ErrHoursChanged = errors.New("hours changed since the pay run was reviewed")

// lockPayPeriod blocks until no other transaction holds workspaceID's pay
// period lock, then holds it until tx ends.
func lockPayPeriod(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, PayPeriodLock, workspaceID); err != nil {
		return fmt.Errorf("lock pay periods: %w", err)
	}
	return nil
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// hoursStamp summarizes the workspace's shifts around a pay period: how
// many there are and their ids and versions, which every correction and
// added shift changes. The window is wider than the period on purpose, so
// a shift that crosses a boundary in any time zone is covered; a change
// just outside the period can only make a save ask for a second review.
func hoursStamp(ctx context.Context, q rowQuerier, workspaceID int, start, end time.Time) (string, error) {
	var n, ids, versions int64
	err := q.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(t.id), 0)::bigint, COALESCE(sum(t.version), 0)::bigint
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $1
		  AND t.clock_in < $3
		  AND (t.clock_out IS NULL OR t.clock_out > $2)`,
		workspaceID, start.AddDate(0, 0, -2), end.AddDate(0, 0, 3)).Scan(&n, &ids, &versions)
	if err != nil {
		return "", fmt.Errorf("hours stamp: %w", err)
	}
	return fmt.Sprintf("%d:%d:%d", n, ids, versions), nil
}
