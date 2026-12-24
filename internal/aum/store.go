package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/assistant"
)

// PGStore keeps executions in Postgres (aum_executions and
// aum_execution_events). Every statement filters by workspace.
type PGStore struct {
	Pool *pgxpool.Pool
}

// NewPGStore returns a store on pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{Pool: pool} }

const execColumns = `id, workspace_id, COALESCE(requested_by, 0), tool, idempotency_key, input_hash, status,
	attempts, lease_until, output, error, retryable, verified, evidence`

func scanExec(row pgx.Row) (Execution, error) {
	var x Execution
	var out, ev []byte
	err := row.Scan(&x.ID, &x.WorkspaceID, &x.RequestedBy, &x.Tool, &x.Key, &x.InputHash, &x.Status,
		&x.Attempts, &x.LeaseUntil, &out, &x.Error, &x.Retryable, &x.Verified, &ev)
	if errors.Is(err, pgx.ErrNoRows) {
		return Execution{}, ErrNotFound
	}
	if len(out) > 0 {
		x.Output = json.RawMessage(out)
	}
	x.Evidence = parseEvidence(ev)
	return x, err
}

// MemberRole returns the user's role in the workspace, or "" if they are
// not a member.
func (s *PGStore) MemberRole(ctx context.Context, workspaceID, userID int) (string, error) {
	var role string
	err := s.Pool.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`,
		workspaceID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// Business returns the workspace's country and currency.
func (s *PGStore) Business(ctx context.Context, workspaceID int) (assistant.Business, error) {
	var b assistant.Business
	err := s.Pool.QueryRow(ctx, `SELECT country, currency FROM workspaces WHERE id = $1`, workspaceID).Scan(&b.Country, &b.Currency)
	return b, err
}

func event(ctx context.Context, tx pgx.Tx, x Execution, actorID int, kind, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO aum_execution_events (execution_id, workspace_id, actor_id, event, detail)
		VALUES ($1, $2, NULLIF($3, 0), $4, $5)`, x.ID, x.WorkspaceID, actorID, kind, detail)
	return err
}

// used records that a specialist's grant ran a tool.
func used(ctx context.Context, tx pgx.Tx, st Start, executionID int64) error {
	if st.GrantID <= 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO aum_access_events (grant_id, workspace_id, actor_id, event, tool, execution_id)
		VALUES ($1, $2, $3, 'used', $4, $5)`, st.GrantID, st.WorkspaceID, st.ActorID, st.Tool, executionID)
	return err
}

// Begin implements Store.
func (s *PGStore) Begin(ctx context.Context, st Start) (exec Execution, run bool, err error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Execution{}, false, err
	}
	defer tx.Rollback(ctx)

	// The membership row, or the specialist's grant, is locked so a
	// removal or revocation cannot commit between the check and the start
	// of the run.
	var one int
	if st.GrantID > 0 {
		err = tx.QueryRow(ctx, `SELECT 1 FROM aum_access_grants WHERE id = $1 AND workspace_id = $2 AND specialist_id = $3
			AND revoked_at IS NULL AND starts_at <= $4 AND expires_at > $4 AND $5 = ANY(tools) FOR SHARE`,
			st.GrantID, st.WorkspaceID, st.ActorID, st.Now, st.Tool).Scan(&one)
	} else {
		err = tx.QueryRow(ctx, `SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
			st.WorkspaceID, st.ActorID).Scan(&one)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if st.GrantID > 0 {
			// Revoked or expired since the executor's check (#914): the
			// refusal goes on that grant's trail, if it is this person's
			// grant in this business. The run is refused either way.
			if _, err := tx.Exec(ctx, `INSERT INTO aum_access_events (grant_id, workspace_id, actor_id, event, tool)
				SELECT id, workspace_id, specialist_id, 'refused', $4 FROM aum_access_grants
				WHERE id = $1 AND workspace_id = $2 AND specialist_id = $3`,
				st.GrantID, st.WorkspaceID, st.ActorID, st.Tool); err != nil {
				log.Printf("⚠️ aum: recording a refusal under grant %d (workspace %d): %v", st.GrantID, st.WorkspaceID, err)
			} else if err := tx.Commit(ctx); err != nil {
				log.Printf("⚠️ aum: recording a refusal under grant %d (workspace %d): %v", st.GrantID, st.WorkspaceID, err)
			}
		}
		return Execution{}, false, ErrDenied
	}
	if err != nil {
		return Execution{}, false, err
	}

	x, err := scanExec(tx.QueryRow(ctx, `INSERT INTO aum_executions
		(workspace_id, requested_by, tool, idempotency_key, input_hash, input, lease_until, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		ON CONFLICT (workspace_id, idempotency_key) DO NOTHING
		RETURNING `+execColumns,
		st.WorkspaceID, st.ActorID, st.Tool, st.Key, st.InputHash, []byte(st.Input), st.LeaseUntil, st.Now))
	switch {
	case err == nil:
		if err := event(ctx, tx, x, st.ActorID, "started", ""); err != nil {
			return Execution{}, false, err
		}
		if err := used(ctx, tx, st, x.ID); err != nil {
			return Execution{}, false, err
		}
		return x, true, tx.Commit(ctx)
	case !errors.Is(err, ErrNotFound):
		return Execution{}, false, err
	}

	// The key exists: lock it and decide.
	x, err = scanExec(tx.QueryRow(ctx, `SELECT `+execColumns+` FROM aum_executions
		WHERE workspace_id = $1 AND idempotency_key = $2 FOR UPDATE`, st.WorkspaceID, st.Key))
	if err != nil {
		return Execution{}, false, err
	}
	// Only the person who made the request may replay or resume it; anyone
	// else gets the same answer as for a key used for something else, and
	// no output.
	if x.RequestedBy != st.ActorID || x.Tool != st.Tool || x.InputHash != st.InputHash {
		return Execution{}, false, ErrKeyReused
	}
	rerun := false
	switch x.Status {
	case StatusSucceeded, StatusCancelled:
	case StatusFailed:
		rerun = x.Retryable
	case StatusRunning:
		if x.LeaseUntil.After(st.Now) {
			return Execution{}, false, ErrInProgress
		}
		if !st.Rerunnable {
			// Interrupted and not safe to run again: report it.
			x, err = scanExec(tx.QueryRow(ctx, `UPDATE aum_executions SET status = 'failed', error = $3, retryable = false,
				updated_at = $4, finished_at = $4 WHERE workspace_id = $1 AND id = $2 RETURNING `+execColumns,
				st.WorkspaceID, x.ID, msgInterrupted, st.Now))
			if err != nil {
				return Execution{}, false, err
			}
			if err := event(ctx, tx, x, st.ActorID, "interrupted", fmt.Sprintf("attempt %d", x.Attempts)); err != nil {
				return Execution{}, false, err
			}
			return x, false, tx.Commit(ctx)
		}
		rerun = true
	}
	if !rerun {
		if err := event(ctx, tx, x, st.ActorID, "replayed", ""); err != nil {
			return Execution{}, false, err
		}
		return x, false, tx.Commit(ctx)
	}
	x, err = scanExec(tx.QueryRow(ctx, `UPDATE aum_executions SET status = 'running', attempts = attempts + 1,
		lease_until = $3, output = NULL, error = '', retryable = false, verified = false, evidence = NULL, updated_at = $4, finished_at = NULL
		WHERE workspace_id = $1 AND id = $2 RETURNING `+execColumns,
		st.WorkspaceID, x.ID, st.LeaseUntil, st.Now))
	if err != nil {
		return Execution{}, false, err
	}
	if err := event(ctx, tx, x, st.ActorID, "resumed", fmt.Sprintf("attempt %d", x.Attempts)); err != nil {
		return Execution{}, false, err
	}
	if err := used(ctx, tx, st, x.ID); err != nil {
		return Execution{}, false, err
	}
	return x, true, tx.Commit(ctx)
}

// Finish implements Store.
func (s *PGStore) Finish(ctx context.Context, workspaceID int, id int64, attempt int, f Finish) (Execution, error) {
	if f.Status != StatusSucceeded && f.Status != StatusFailed {
		return Execution{}, fmt.Errorf("aum: finish with status %q", f.Status)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Execution{}, err
	}
	defer tx.Rollback(ctx)
	var out []byte
	if len(f.Output) > 0 {
		out = f.Output
	}
	// Evidence is kept only for a run that succeeded: a failed run
	// verified nothing that can be relied on.
	var ev []byte
	if f.Status == StatusSucceeded {
		ev = evidenceJSON(CleanEvidence(f.Evidence))
	}
	x, err := scanExec(tx.QueryRow(ctx, `UPDATE aum_executions SET status = $4, output = $5, error = $6, retryable = $7,
		verified = $8, evidence = $9::jsonb, updated_at = NOW(), finished_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND attempts = $3 AND status = 'running'
		RETURNING `+execColumns, workspaceID, id, attempt, f.Status, out, f.Error, f.Retryable, f.Verified, ev))
	kind, detail := f.Status, f.Error
	if errors.Is(err, ErrNotFound) {
		// Cancelled or taken over meanwhile: keep what is stored, and
		// note that this run finished late.
		x, err = scanExec(tx.QueryRow(ctx, `SELECT `+execColumns+` FROM aum_executions WHERE workspace_id = $1 AND id = $2`,
			workspaceID, id))
		kind, detail = "late_result", fmt.Sprintf("attempt %d ended %s after the record became %s", attempt, f.Status, x.Status)
	}
	if err != nil {
		return Execution{}, err
	}
	if err := event(ctx, tx, x, 0, kind, detail); err != nil {
		return Execution{}, err
	}
	return x, tx.Commit(ctx)
}

// Cancel implements Store. Only a running execution changes.
func (s *PGStore) Cancel(ctx context.Context, workspaceID, actorID int, key string) (Execution, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Execution{}, err
	}
	defer tx.Rollback(ctx)
	x, err := scanExec(tx.QueryRow(ctx, `UPDATE aum_executions SET status = 'cancelled', updated_at = NOW(), finished_at = NOW()
		WHERE workspace_id = $1 AND idempotency_key = $2 AND status = 'running' RETURNING `+execColumns, workspaceID, key))
	if errors.Is(err, ErrNotFound) {
		return s.Get(ctx, workspaceID, key)
	}
	if err != nil {
		return Execution{}, err
	}
	if err := event(ctx, tx, x, actorID, "cancelled", ""); err != nil {
		return Execution{}, err
	}
	return x, tx.Commit(ctx)
}

// Get implements Store.
func (s *PGStore) Get(ctx context.Context, workspaceID int, key string) (Execution, error) {
	return scanExec(s.Pool.QueryRow(ctx, `SELECT `+execColumns+` FROM aum_executions
		WHERE workspace_id = $1 AND idempotency_key = $2`, workspaceID, key))
}

// Events lists an execution's audit trail, oldest first, in one workspace.
func (s *PGStore) Events(ctx context.Context, workspaceID int, id int64) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT event FROM aum_execution_events
		WHERE workspace_id = $1 AND execution_id = $2 ORDER BY id`, workspaceID, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
