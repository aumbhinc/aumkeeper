package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AumKeeper staff preparing a store's routines (#1683). With the 'routines'
// scope of the owner's support access (#870), or in a business nobody has
// claimed yet, staff may enter the answers about the store, its times and
// a set of routines. Everything is a draft or an estimate: staff can never
// turn a routine on, and they save nothing while a routine is on or paused.

// ErrRoutinesStarted means the business has routines that are on or paused,
// so its own owner and admins change them now.
var ErrRoutinesStarted = errors.New("routines are already running at this business")

// ErrEstimatesUnconfirmed means answers that AumKeeper staff estimated are
// waiting for the owner, so nothing can be turned on yet.
var ErrEstimatesUnconfirmed = errors.New("estimated answers are not confirmed")

// routineDB is what the routines repository runs on: the pool, or one
// transaction that a caller opened.
type routineDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (r *RoutineRepository) db() routineDB {
	if r.tx != nil {
		return r.tx
	}
	return r.repos.DB
}

// OnTx returns the repository working inside tx. A caller can then do
// several of its steps, and something of its own, as one change that is
// saved whole or not at all. Its own transactions become savepoints.
func (r *RoutineRepository) OnTx(tx pgx.Tx) *RoutineRepository {
	return &RoutineRepository{repos: r.repos, tx: tx}
}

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

// SupportRoutinesStarted reports whether ws has a routine that is on or
// paused. Staff prepare only while there is none.
func SupportRoutinesStarted(ctx context.Context, pool *pgxpool.Pool, ws int) (bool, error) {
	var started bool
	err := pool.QueryRow(ctx, routinesStarted, ws).Scan(&started)
	return started, err
}

const routinesStarted = `SELECT EXISTS (SELECT 1 FROM routines WHERE workspace_id = $1 AND status IN ('active', 'paused'))`

// WithSupportRoutines runs one staff change to ws's routine setup as a
// single transaction: the grant is read under the business's row lock,
// write saves through the transaction it is given, and the estimate mark
// and the audit entry go in with it. Either all of it is kept or none, so
// an answer that staff entered can never be in the business without its
// mark, whatever cuts the request off.
//
// Revoking, granting and claiming take the same row FOR UPDATE and so
// wait, as does the owner turning routines on (RoutineRepository.Approve);
// each then sees what this change left.
//
// write returns what to record. When estimate is set the change is to the
// answers about the store or its times: the business is marked as holding
// estimates, which the owner must confirm before anything is turned on.
func WithSupportRoutines(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, action string, estimate bool,
	write func(pgx.Tx, SupportWorkspace) (detail map[string]any, err error)) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	w := SupportWorkspace{ID: ws}
	err = tx.QueryRow(ctx, `SELECT unclaimed, name, COALESCE(time_zone, '') FROM workspaces WHERE id = $1 FOR UPDATE`, ws).
		Scan(&w.Unclaimed, &w.Name, &w.TimeZone)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotProspect
	}
	if err != nil {
		return err // a fault of ours is not "no such business"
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
	detail, err := write(tx, w)
	if err != nil {
		return err
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["delegated"] = !w.Unclaimed
	if estimate {
		if _, err := tx.Exec(ctx, `
			INSERT INTO routine_settings (workspace_id, estimated_at, estimated_by) VALUES ($1, clock_timestamp(), $2)
			ON CONFLICT (workspace_id) DO UPDATE SET estimated_at = EXCLUDED.estimated_at, estimated_by = EXCLUDED.estimated_by`, ws, admin); err != nil {
			return err
		}
	}
	if err := audit(ctx, tx, ws, admin, action, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Estimated returns when AumKeeper staff last entered ws's answers or times
// as estimates that the owner has not confirmed, or the zero time.
func (r *RoutineRepository) Estimated(ctx context.Context, ws int) (time.Time, error) {
	var at *time.Time
	err := r.db().QueryRow(ctx, `SELECT estimated_at FROM routine_settings WHERE workspace_id = $1`, ws).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && at == nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return *at, nil
}

// ConfirmEstimates records that the owner, signed in as email, read the
// estimates entered at and confirmed them. The confirmation stays in the
// business's support history. False means staff changed them again since.
func (r *RoutineRepository) ConfirmEstimates(ctx context.Context, ws int, at time.Time, email string) (bool, error) {
	done := false
	err := pgx.BeginFunc(ctx, r.db(), func(tx pgx.Tx) error {
		var by string
		err := tx.QueryRow(ctx, `
			WITH was AS (SELECT estimated_by FROM routine_settings WHERE workspace_id = $1 AND estimated_at = $2 FOR UPDATE)
			UPDATE routine_settings s SET estimated_at = NULL, estimated_by = '', updated_at = NOW()
			FROM was WHERE s.workspace_id = $1 RETURNING was.estimated_by`, ws, at).Scan(&by)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		done = true
		return audit(ctx, tx, ws, email, "routines_estimates_confirmed", map[string]any{"estimated_by": by, "estimated_at": at.UTC().Format(time.RFC3339)})
	})
	return done, err
}
