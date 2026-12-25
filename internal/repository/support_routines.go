package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AumKeeper staff preparing a store's routines (#1683). With the 'routines'
// scope of the owner's support access (#870), or in a business nobody has
// claimed yet, staff may enter the answers about the store, its times and
// a set of routines. Everything is a draft or an estimate: staff can never
// turn a routine on, and nothing is touched once any routine has been.

// ErrRoutinesStarted means the business has turned routines on, so its own
// owner and admins change them now.
var ErrRoutinesStarted = errors.New("routines are already running at this business")

// ErrEstimatesUnconfirmed means answers that AumKeeper staff estimated are
// waiting for the owner, so nothing can be turned on yet.
var ErrEstimatesUnconfirmed = errors.New("estimated answers are not confirmed")

// SupportWorkspace is what the staff page needs to know about a business.
type SupportWorkspace struct {
	ID        int
	Name      string
	TimeZone  string
	Unclaimed bool
}

// SupportRoutinesWorkspace says whether staff may see ws's routine setup
// now: it is unclaimed, or its owner's grant includes 'routines'.
// ErrNotProspect otherwise.
func SupportRoutinesWorkspace(ctx context.Context, pool *pgxpool.Pool, ws int) (SupportWorkspace, error) {
	w := SupportWorkspace{ID: ws}
	var granted bool
	err := pool.QueryRow(ctx, `
		SELECT w.unclaimed, w.name, COALESCE(w.time_zone, ''), EXISTS (SELECT 1 FROM support_delegations d
			WHERE d.workspace_id = w.id AND d.revoked_at IS NULL AND d.expires_at > now() AND 'routines' = ANY(d.scopes))
		FROM workspaces w WHERE w.id = $1`, ws).Scan(&w.Unclaimed, &w.Name, &w.TimeZone, &granted)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !w.Unclaimed && !granted) {
		return w, ErrNotProspect
	}
	return w, err
}

// SupportRoutinesStarted reports whether ws has a routine that was ever
// turned on. Staff prepare only before that.
func SupportRoutinesStarted(ctx context.Context, pool *pgxpool.Pool, ws int) (bool, error) {
	var started bool
	err := pool.QueryRow(ctx, routinesStarted, ws).Scan(&started)
	return started, err
}

const routinesStarted = `SELECT EXISTS (SELECT 1 FROM routines WHERE workspace_id = $1 AND status IN ('active', 'paused'))`

// WithSupportRoutines runs one staff change to ws's routine setup.
//
// The routines repository finishes its work on its own connections, so the
// grant cannot be checked in the same transaction as the write. Instead
// this holds the business's row lock for the whole change: the grant is
// read under it, write runs, and the audit entry commits before the lock
// goes. Revoking and granting take the same row FOR UPDATE and so wait;
// so does the owner turning routines on (RoutineRepository.Approve). The
// lock is FOR NO KEY UPDATE, not FOR UPDATE as in lockEditable, because
// each insert write makes takes FOR KEY SHARE on this row for its foreign
// key and would otherwise wait for us for ever.
//
// write returns what to record. partial means it failed after it may have
// saved something; that is recorded too, marked incomplete. When estimate
// is set the change is to the answers about the store or its times: the
// business is marked as holding estimates, which the owner must confirm.
func WithSupportRoutines(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, action string, estimate bool,
	write func(SupportWorkspace) (detail map[string]any, partial bool, err error)) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	w := SupportWorkspace{ID: ws}
	if err := tx.QueryRow(ctx, `SELECT unclaimed, name, COALESCE(time_zone, '') FROM workspaces WHERE id = $1 FOR NO KEY UPDATE`, ws).
		Scan(&w.Unclaimed, &w.Name, &w.TimeZone); err != nil {
		return ErrNotProspect
	}
	if !w.Unclaimed {
		// A fresh statement after the lock, as in lockEditable: the locking
		// one can have a snapshot from before a revoke that just finished.
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM support_delegations
			WHERE workspace_id = $1 AND revoked_at IS NULL AND expires_at > statement_timestamp() AND 'routines' = ANY(scopes))`, ws).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNotProspect
		}
	}
	var started bool
	if err := tx.QueryRow(ctx, routinesStarted, ws).Scan(&started); err != nil {
		return err
	}
	if started {
		return ErrRoutinesStarted
	}
	detail, partial, werr := write(w)
	if werr != nil && !partial {
		return werr // nothing was saved, so there is nothing to record
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["delegated"] = !w.Unclaimed
	if partial {
		detail["incomplete"] = true
	}
	if estimate {
		if _, err := tx.Exec(ctx, `
			INSERT INTO routine_settings (workspace_id, estimated_at, estimated_by) VALUES ($1, clock_timestamp(), $2)
			ON CONFLICT (workspace_id) DO UPDATE SET estimated_at = EXCLUDED.estimated_at, estimated_by = EXCLUDED.estimated_by`, ws, admin); err != nil {
			return errors.Join(werr, err)
		}
	}
	if err := audit(ctx, tx, ws, admin, action, detail); err != nil {
		return errors.Join(werr, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.Join(werr, err)
	}
	return werr
}

// Estimated returns when AumKeeper staff last entered ws's answers or times
// as estimates that the owner has not confirmed, or the zero time.
func (r *RoutineRepository) Estimated(ctx context.Context, ws int) (time.Time, error) {
	var at *time.Time
	err := r.repos.DB.QueryRow(ctx, `SELECT estimated_at FROM routine_settings WHERE workspace_id = $1`, ws).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && at == nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return *at, nil
}

// ConfirmEstimates records that the owner read the estimates entered at
// and confirmed them. False means staff changed them again since.
func (r *RoutineRepository) ConfirmEstimates(ctx context.Context, ws int, at time.Time) (bool, error) {
	tag, err := r.repos.DB.Exec(ctx, `UPDATE routine_settings SET estimated_at = NULL, estimated_by = '', updated_at = NOW()
		WHERE workspace_id = $1 AND estimated_at = $2`, ws, at)
	return err == nil && tag.RowsAffected() == 1, err
}
