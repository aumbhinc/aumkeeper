package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGObjectives keeps objectives in Postgres. It is a type of its own, not
// more methods on PGStore, whose Get, Cancel and Events already mean
// executions.
type PGObjectives struct {
	Pool *pgxpool.Pool
}

// NewPGObjectives returns a store on pool.
func NewPGObjectives(pool *pgxpool.Pool) *PGObjectives { return &PGObjectives{Pool: pool} }

var (
	_ ObjectiveStore = (*PGObjectives)(nil)
	_ StepRunner     = (*Executor)(nil)
	_ RoleLookup     = (*PGStore)(nil)
)

// Objectives in Postgres (aum_objectives, aum_objective_tasks and
// aum_objective_events). Every statement filters by workspace, and every
// change to an objective runs under that objective's row lock, so a claim,
// a cancel, an approval and a settle never interleave.

const objColumns = `id, workspace_id, requested_by, idempotency_key, plan_hash, title, status, max_parallel,
	interventions, created_at, finished_at`

const taskColumns = `id, objective_id, seq, ref, tool, input, deps, status, attempts, max_attempts, not_before,
	lease_until, output, error, verified, evidence`

// depsDone is true for a task (alias t) whose dependencies all succeeded.
const depsDone = `NOT EXISTS (SELECT 1 FROM unnest(t.deps) AS d(ref)
	LEFT JOIN aum_objective_tasks x ON x.objective_id = t.objective_id AND x.ref = d.ref
	WHERE x.status IS DISTINCT FROM 'succeeded')`

// depsDead is true for a task (alias t) with a dependency that can no
// longer succeed.
const depsDead = `EXISTS (SELECT 1 FROM unnest(t.deps) AS d(ref)
	JOIN aum_objective_tasks x ON x.objective_id = t.objective_id AND x.ref = d.ref
	WHERE x.status IN ('failed', 'skipped', 'cancelled'))`

func scanObjective(row pgx.Row) (Objective, error) {
	var o Objective
	err := row.Scan(&o.ID, &o.WorkspaceID, &o.RequestedBy, &o.Key, &o.PlanHash, &o.Title, &o.Status, &o.MaxParallel,
		&o.Interventions, &o.CreatedAt, &o.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Objective{}, ErrNotFound
	}
	return o, err
}

func scanTask(row pgx.Row) (Task, error) {
	var t Task
	var input, output, ev []byte
	err := row.Scan(&t.ID, &t.ObjectiveID, &t.Seq, &t.Ref, &t.Tool, &input, &t.Deps, &t.Status, &t.Attempts,
		&t.MaxAttempts, &t.NotBefore, &t.LeaseUntil, &output, &t.Error, &t.Verified, &ev)
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if len(input) > 0 {
		t.Input = input
	}
	if len(output) > 0 {
		t.Output = output
	}
	t.Evidence = parseEvidence(ev)
	return t, err
}

func collectTasks(rows pgx.Rows, err error) ([]Task, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Task) int { return a.Seq - b.Seq })
	return out, nil
}

func objEvent(ctx context.Context, tx pgx.Tx, ws int, id int64, actor int, ref, kind, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO aum_objective_events (objective_id, workspace_id, actor_id, task_ref, event, detail)
		VALUES ($1, $2, NULLIF($3, 0), $4, $5, $6)`, id, ws, actor, ref, kind, detail)
	return err
}

// objEvidenceEvent adds a line to the trail carrying a step's evidence
// (#918).
func objEvidenceEvent(ctx context.Context, tx pgx.Tx, ws int, id int64, actor int, ref, kind, detail string, ev []Evidence) error {
	_, err := tx.Exec(ctx, `INSERT INTO aum_objective_events (objective_id, workspace_id, actor_id, task_ref, event, detail, evidence)
		VALUES ($1, $2, NULLIF($3, 0), $4, $5, $6, $7::jsonb)`, id, ws, actor, ref, kind, detail, evidenceJSON(ev))
	return err
}

// msgNothingVerified is the trail's note on a step that succeeded without
// evidence: it ran, and nothing about its result was checked.
const msgNothingVerified = "ran; its tool reported nothing it checked, so nothing was verified"

// notice records one notice for the objective's requester, once: a repeat
// of the same event is a no-op (#954).
func notice(ctx context.Context, tx pgx.Tx, o Objective, kind, ref string) error {
	_, err := tx.Exec(ctx, `INSERT INTO aum_session_notices (workspace_id, objective_id, user_id, kind, ref)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (objective_id, kind, ref) DO NOTHING`,
		o.WorkspaceID, o.ID, o.RequestedBy, kind, ref)
	return err
}

// resolveNotices marks an objective's "needs approval" notices seen: the
// person decided, or the objective was stopped, so nothing waits for them.
func resolveNotices(ctx context.Context, tx pgx.Tx, ws int, id int64, ref string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE aum_session_notices SET seen_at = $4
		WHERE workspace_id = $1 AND objective_id = $2 AND kind = 'needs_approval' AND seen_at IS NULL
		AND ($3::text = '' OR ref = $3::text)`, ws, id, ref, now)
	return err
}

// lockObjective locks the objective's row and returns it.
func lockObjective(ctx context.Context, tx pgx.Tx, ws int, id int64) (Objective, error) {
	return scanObjective(tx.QueryRow(ctx, `SELECT `+objColumns+` FROM aum_objectives
		WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, ws, id))
}

// Create implements ObjectiveStore.
func (s *PGObjectives) Create(ctx context.Context, ws, actorID int, key string, p Plan, hash string, now time.Time) (Objective, []Task, bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Objective{}, nil, false, err
	}
	defer tx.Rollback(ctx)

	// The membership row is locked so a removal cannot commit between the
	// check and the creation.
	var one int
	err = tx.QueryRow(ctx, `SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
		ws, actorID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return Objective{}, nil, false, ErrDenied
	}
	if err != nil {
		return Objective{}, nil, false, err
	}

	o, err := scanObjective(tx.QueryRow(ctx, `INSERT INTO aum_objectives
		(workspace_id, requested_by, idempotency_key, plan_hash, title, max_parallel, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
		ON CONFLICT (workspace_id, idempotency_key) DO NOTHING
		RETURNING `+objColumns, ws, actorID, key, hash, p.Title, p.MaxParallel, now))
	switch {
	case err == nil:
		for i, st := range p.Steps {
			input := []byte(st.Input)
			if st.Approval {
				input = []byte(`{}`)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO aum_objective_tasks
				(objective_id, workspace_id, seq, ref, tool, input, deps, max_attempts, not_before, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $9)`,
				o.ID, ws, i, st.Ref, st.Tool, input, nonNil(st.After), st.MaxAttempts, now); err != nil {
				return Objective{}, nil, false, err
			}
		}
		if err := objEvent(ctx, tx, ws, o.ID, actorID, "", "created", fmt.Sprintf("%d steps", len(p.Steps))); err != nil {
			return Objective{}, nil, false, err
		}
		tasks, err := collectTasks(tx.Query(ctx, `SELECT `+taskColumns+` FROM aum_objective_tasks
			WHERE workspace_id = $1 AND objective_id = $2`, ws, o.ID))
		if err != nil {
			return Objective{}, nil, false, err
		}
		return o, tasks, true, tx.Commit(ctx)
	case !errors.Is(err, ErrNotFound):
		return Objective{}, nil, false, err
	}

	// The key exists: the same person and plan get the stored objective.
	o, err = scanObjective(tx.QueryRow(ctx, `SELECT `+objColumns+` FROM aum_objectives
		WHERE workspace_id = $1 AND idempotency_key = $2 FOR SHARE`, ws, key))
	if err != nil {
		return Objective{}, nil, false, err
	}
	if o.RequestedBy != actorID || o.PlanHash != hash {
		return Objective{}, nil, false, ErrKeyReused
	}
	tasks, err := collectTasks(tx.Query(ctx, `SELECT `+taskColumns+` FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2`, ws, o.ID))
	if err != nil {
		return Objective{}, nil, false, err
	}
	return o, tasks, false, tx.Commit(ctx)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Get implements ObjectiveStore.
func (s *PGObjectives) Get(ctx context.Context, ws int, id int64) (Objective, []Task, error) {
	o, err := scanObjective(s.Pool.QueryRow(ctx, `SELECT `+objColumns+` FROM aum_objectives
		WHERE workspace_id = $1 AND id = $2`, ws, id))
	if err != nil {
		return Objective{}, nil, err
	}
	tasks, err := collectTasks(s.Pool.Query(ctx, `SELECT `+taskColumns+` FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2`, ws, id))
	return o, tasks, err
}

// Events implements ObjectiveStore.
func (s *PGObjectives) Events(ctx context.Context, ws int, id int64) ([]Event, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, COALESCE(actor_id, 0), task_ref, event, detail, created_at, evidence
		FROM aum_objective_events WHERE workspace_id = $1 AND objective_id = $2 ORDER BY id`, ws, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) {
		var e Event
		var ev []byte
		err := r.Scan(&e.ID, &e.ActorID, &e.TaskRef, &e.Event, &e.Detail, &e.CreatedAt, &ev)
		e.Evidence = parseEvidence(ev)
		return e, err
	})
}

// refsOf runs a statement that returns task refs.
func refsOf(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Claim implements ObjectiveStore.
func (s *PGObjectives) Claim(ctx context.Context, ws int, id int64, now, lease time.Time) (Claimed, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Claimed{}, err
	}
	defer tx.Rollback(ctx)

	o, err := lockObjective(ctx, tx, ws, id)
	if err != nil {
		return Claimed{}, err
	}
	if o.Status != ObjectiveRunning {
		return Claimed{}, tx.Commit(ctx)
	}

	// Tasks whose lease ran out were cut off by a crash or a restart. They
	// go back to pending; the executor's record decides whether the tool
	// runs again.
	recovered, err := refsOf(ctx, tx, `UPDATE aum_objective_tasks SET status = 'pending', lease_until = NULL, updated_at = $3
		WHERE workspace_id = $1 AND objective_id = $2 AND status = 'running' AND lease_until < $3 RETURNING ref`, ws, id, now)
	if err != nil {
		return Claimed{}, err
	}
	for _, ref := range recovered {
		if err := objEvent(ctx, tx, ws, id, 0, ref, "recovered", "its lease ended before it reported"); err != nil {
			return Claimed{}, err
		}
	}

	// Tasks that depend on one that cannot succeed are skipped, repeatedly,
	// so the skip reaches the end of the chain.
	for range MaxSteps {
		skipped, err := refsOf(ctx, tx, `UPDATE aum_objective_tasks t SET status = 'skipped', error = $4, finished_at = $3, updated_at = $3
			WHERE t.workspace_id = $1 AND t.objective_id = $2 AND t.status = 'pending' AND `+depsDead+` RETURNING t.ref`,
			ws, id, now, stepFailedMessage)
		if err != nil {
			return Claimed{}, err
		}
		if len(skipped) == 0 {
			break
		}
		for _, ref := range skipped {
			if err := objEvent(ctx, tx, ws, id, 0, ref, "skipped", stepFailedMessage); err != nil {
				return Claimed{}, err
			}
		}
	}

	// Approval steps whose dependencies succeeded now wait for a person.
	waiting, err := refsOf(ctx, tx, `UPDATE aum_objective_tasks t SET status = 'awaiting_approval', updated_at = $3
		WHERE t.workspace_id = $1 AND t.objective_id = $2 AND t.status = 'pending' AND t.tool = '' AND `+depsDone+` RETURNING t.ref`,
		ws, id, now)
	if err != nil {
		return Claimed{}, err
	}
	for _, ref := range waiting {
		if err := objEvent(ctx, tx, ws, id, 0, ref, "awaiting_approval", ""); err != nil {
			return Claimed{}, err
		}
		if err := notice(ctx, tx, o, "needs_approval", ref); err != nil {
			return Claimed{}, err
		}
	}

	var running int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2 AND status = 'running'`, ws, id).Scan(&running); err != nil {
		return Claimed{}, err
	}
	var c Claimed
	if free := o.MaxParallel - running; free > 0 {
		c.Tasks, err = collectTasks(tx.Query(ctx, `WITH due AS (
				SELECT t.id AS tid FROM aum_objective_tasks t
				WHERE t.workspace_id = $1 AND t.objective_id = $2 AND t.status = 'pending' AND t.tool <> ''
				  AND t.not_before <= $3 AND `+depsDone+`
				ORDER BY t.seq LIMIT $5 FOR UPDATE)
			UPDATE aum_objective_tasks SET status = 'running', attempts = attempts + 1, lease_until = $4, updated_at = $3
			FROM due WHERE aum_objective_tasks.id = due.tid RETURNING `+taskColumns, ws, id, now, lease, free))
		if err != nil {
			return Claimed{}, err
		}
		for _, t := range c.Tasks {
			if err := objEvent(ctx, tx, ws, id, 0, t.Ref, "dispatched", fmt.Sprintf("attempt %d", t.Attempts)); err != nil {
				return Claimed{}, err
			}
		}
	}
	if len(c.Tasks) > 0 {
		rows, err := tx.Query(ctx, `SELECT ref, output FROM aum_objective_tasks
			WHERE workspace_id = $1 AND objective_id = $2 AND status = 'succeeded' AND output IS NOT NULL`, ws, id)
		if err != nil {
			return Claimed{}, err
		}
		c.Outputs = map[string]json.RawMessage{}
		for rows.Next() {
			var ref string
			var out []byte
			if err := rows.Scan(&ref, &out); err != nil {
				rows.Close()
				return Claimed{}, err
			}
			c.Outputs[ref] = out
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return Claimed{}, err
		}
	}
	// A retry that is not due yet: tell the engine when, so it need not poll.
	var next *time.Time
	if err := tx.QueryRow(ctx, `SELECT MIN(t.not_before) FROM aum_objective_tasks t
		WHERE t.workspace_id = $1 AND t.objective_id = $2 AND t.status = 'pending' AND t.tool <> ''
		  AND t.not_before > $3 AND `+depsDone, ws, id, now).Scan(&next); err != nil {
		return Claimed{}, err
	}
	c.NextAt = next
	return c, tx.Commit(ctx)
}

// Complete implements ObjectiveStore.
func (s *PGObjectives) Complete(ctx context.Context, ws int, taskID int64, attempt int, o Outcome, now time.Time) error {
	var (
		status, event string
		attemptsDelta int
		notBefore     *time.Time
		output        []byte
		finished      *time.Time
		evidence      []Evidence
		detail        = o.Error
	)
	switch o.Kind {
	case OutcomeSucceeded:
		status, event, finished = TaskSucceeded, "succeeded", &now
		output = o.Output
		// Evidence is kept only with a success, and only a verified one.
		if o.Verified {
			evidence = CleanEvidence(o.Evidence)
		}
		if len(evidence) == 0 {
			detail = msgNothingVerified
		}
	case OutcomeRetry:
		status, event, notBefore = TaskPending, "retry_scheduled", &o.NotBefore
	case OutcomeFailed:
		status, event, finished = TaskFailed, "failed", &now
	case OutcomeCancelled:
		status, event, finished = TaskCancelled, "cancelled", &now
	case OutcomeRelease:
		status, event, notBefore, attemptsDelta = TaskPending, "released", &o.NotBefore, -1
	default:
		return fmt.Errorf("aum: complete with outcome %q", o.Kind)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var (
		ref   string
		objID int64
	)
	err = tx.QueryRow(ctx, `UPDATE aum_objective_tasks SET status = $4, attempts = attempts + $5,
		not_before = COALESCE($6::timestamptz, not_before), output = COALESCE($7::jsonb, output), verified = $8, error = $9,
		lease_until = NULL, finished_at = $10::timestamptz, updated_at = $11, evidence = $12::jsonb
		WHERE workspace_id = $1 AND id = $2 AND attempts = $3 AND status = 'running'
		RETURNING ref, objective_id`,
		ws, taskID, attempt, status, attemptsDelta, notBefore, output, o.Verified, o.Error, finished, now,
		evidenceJSON(evidence)).Scan(&ref, &objID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Cancelled or taken over meanwhile: keep what is stored and note
		// that this dispatch finished late.
		err = tx.QueryRow(ctx, `SELECT ref, objective_id FROM aum_objective_tasks WHERE workspace_id = $1 AND id = $2`,
			ws, taskID).Scan(&ref, &objID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := objEvent(ctx, tx, ws, objID, 0, ref, "late_result", fmt.Sprintf("attempt %d ended %s after the task changed", attempt, o.Kind)); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return ErrStale
	}
	if err != nil {
		return err
	}
	if err := objEvidenceEvent(ctx, tx, ws, objID, 0, ref, event, detail, evidence); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Approve implements ObjectiveStore.
func (s *PGObjectives) Approve(ctx context.Context, ws, actorID int, id int64, ref string, approve bool, now time.Time) (Task, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback(ctx)
	o, err := lockObjective(ctx, tx, ws, id)
	if err != nil {
		return Task{}, err
	}
	t, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2 AND ref = $3 AND tool = '' FOR UPDATE`, ws, id, ref))
	if err != nil {
		return Task{}, err
	}
	if t.Status != TaskAwaitingApproval || o.Status != ObjectiveRunning {
		// A repeated decision gives the same answer, not an error.
		if (approve && t.Status == TaskSucceeded) || (!approve && t.Status == TaskFailed && t.Error == msgNotApproved) {
			return t, tx.Commit(ctx)
		}
		return Task{}, ErrNotAwaiting
	}
	status, event, msg := TaskSucceeded, "approved", ""
	var evidence []Evidence
	if approve {
		// The approval is the step's evidence: who approved it (#918).
		evidence = []Evidence{{Check: "A person approved this step", Observed: "approved",
			Sources: []string{Source("user", int64(actorID))}}}
	} else {
		status, event, msg = TaskFailed, "rejected", msgNotApproved
	}
	t, err = scanTask(tx.QueryRow(ctx, `UPDATE aum_objective_tasks SET status = $3, error = $4, verified = $5, finished_at = $6,
		updated_at = $6, evidence = $7::jsonb WHERE id = $1 AND workspace_id = $2 RETURNING `+taskColumns,
		t.ID, ws, status, msg, approve, now, evidenceJSON(evidence)))
	if err != nil {
		return Task{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE aum_objectives SET interventions = interventions + 1, updated_at = $3
		WHERE workspace_id = $1 AND id = $2`, ws, id, now); err != nil {
		return Task{}, err
	}
	if err := objEvidenceEvent(ctx, tx, ws, id, actorID, ref, event, "", evidence); err != nil {
		return Task{}, err
	}
	if err := resolveNotices(ctx, tx, ws, id, ref, now); err != nil {
		return Task{}, err
	}
	return t, tx.Commit(ctx)
}

// msgNotApproved is the error stored on a rejected approval step.
const msgNotApproved = "A person did not approve this step."

// Cancel implements ObjectiveStore.
func (s *PGObjectives) Cancel(ctx context.Context, ws, actorID int, id int64, now time.Time) (Objective, []string, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Objective{}, nil, err
	}
	defer tx.Rollback(ctx)
	o, err := lockObjective(ctx, tx, ws, id)
	if err != nil {
		return Objective{}, nil, err
	}
	if o.Status != ObjectiveRunning && o.Status != ObjectivePaused {
		return o, nil, tx.Commit(ctx)
	}
	running, err := refsOf(ctx, tx, `SELECT ref FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2 AND status = 'running' AND tool <> ''`, ws, id)
	if err != nil {
		return Objective{}, nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE aum_objective_tasks SET status = 'cancelled', lease_until = NULL, finished_at = $3, updated_at = $3
		WHERE workspace_id = $1 AND objective_id = $2 AND status IN ('pending', 'running', 'awaiting_approval')`, ws, id, now); err != nil {
		return Objective{}, nil, err
	}
	o, err = scanObjective(tx.QueryRow(ctx, `UPDATE aum_objectives SET status = 'cancelled', interventions = interventions + 1,
		finished_at = $3, updated_at = $3 WHERE workspace_id = $1 AND id = $2 RETURNING `+objColumns, ws, id, now))
	if err != nil {
		return Objective{}, nil, err
	}
	if err := objEvent(ctx, tx, ws, id, actorID, "", "cancelled", fmt.Sprintf("%d running", len(running))); err != nil {
		return Objective{}, nil, err
	}
	if err := resolveNotices(ctx, tx, ws, id, "", now); err != nil {
		return Objective{}, nil, err
	}
	keys := make([]string, len(running))
	for i, ref := range running {
		keys[i] = ExecKey(id, ref)
	}
	return o, keys, tx.Commit(ctx)
}

// Pause implements ObjectiveStore. Claim and Settle act only on a running
// objective, so once the row says paused nothing new is dispatched, whatever
// worker asks; tasks already running keep their leases and store their
// results through Complete.
func (s *PGObjectives) Pause(ctx context.Context, ws, actorID int, id int64, now time.Time) (Objective, error) {
	return s.moveObjective(ctx, ws, actorID, id, now, ObjectiveRunning, ObjectivePaused, "paused")
}

// Resume implements ObjectiveStore.
func (s *PGObjectives) Resume(ctx context.Context, ws, actorID int, id int64, now time.Time) (Objective, error) {
	return s.moveObjective(ctx, ws, actorID, id, now, ObjectivePaused, ObjectiveRunning, "resumed")
}

// moveObjective changes a running objective to paused or back, under its
// row lock. An objective already in the target state is returned as it is.
func (s *PGObjectives) moveObjective(ctx context.Context, ws, actorID int, id int64, now time.Time, from, to, event string) (Objective, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Objective{}, err
	}
	defer tx.Rollback(ctx)
	o, err := lockObjective(ctx, tx, ws, id)
	if err != nil {
		return Objective{}, err
	}
	switch o.Status {
	case to:
		return o, tx.Commit(ctx)
	case from:
	default:
		return Objective{}, ErrFinished
	}
	bump := 0
	if to == ObjectivePaused {
		// Stepping in to hold a session counts as an intervention.
		bump = 1
	}
	o, err = scanObjective(tx.QueryRow(ctx, `UPDATE aum_objectives SET status = $3, interventions = interventions + $4,
		updated_at = $5 WHERE workspace_id = $1 AND id = $2 RETURNING `+objColumns, ws, id, to, bump, now))
	if err != nil {
		return Objective{}, err
	}
	if err := objEvent(ctx, tx, ws, id, actorID, "", event, ""); err != nil {
		return Objective{}, err
	}
	return o, tx.Commit(ctx)
}

// Settle implements ObjectiveStore.
func (s *PGObjectives) Settle(ctx context.Context, ws int, id int64, now time.Time) (Objective, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Objective{}, err
	}
	defer tx.Rollback(ctx)
	o, err := lockObjective(ctx, tx, ws, id)
	if err != nil {
		return Objective{}, err
	}
	if o.Status != ObjectiveRunning {
		return o, tx.Commit(ctx)
	}
	var open, notDone int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('pending', 'running', 'awaiting_approval')),
		count(*) FILTER (WHERE status <> 'succeeded') FROM aum_objective_tasks
		WHERE workspace_id = $1 AND objective_id = $2`, ws, id).Scan(&open, &notDone); err != nil {
		return Objective{}, err
	}
	if open > 0 {
		return o, tx.Commit(ctx)
	}
	status, event := ObjectiveSucceeded, "objective_succeeded"
	if notDone > 0 {
		status, event = ObjectiveFailed, "objective_failed"
	}
	o, err = scanObjective(tx.QueryRow(ctx, `UPDATE aum_objectives SET status = $3, finished_at = $4, updated_at = $4
		WHERE workspace_id = $1 AND id = $2 RETURNING `+objColumns, ws, id, status, now))
	if err != nil {
		return Objective{}, err
	}
	if err := objEvent(ctx, tx, ws, id, 0, "", event, fmt.Sprintf("%d of the steps did not succeed", notDone)); err != nil {
		return Objective{}, err
	}
	if err := notice(ctx, tx, o, status, ""); err != nil {
		return Objective{}, err
	}
	return o, tx.Commit(ctx)
}

// Open implements ObjectiveStore. An objective is open when a task of it
// can be dispatched, skipped or recovered now, or when every task is done
// but the objective was never settled. One waiting only for a person or for
// a later retry is not.
func (s *PGObjectives) Open(ctx context.Context, now time.Time, limit int) ([]OpenRef, error) {
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT o.workspace_id, o.id FROM aum_objectives o
		JOIN aum_objective_tasks t ON t.objective_id = o.id
		WHERE o.status = 'running' AND (
			(t.status = 'running' AND t.lease_until < $1)
			OR (t.status = 'pending' AND t.not_before <= $1 AND (`+depsDone+` OR `+depsDead+`))
			OR NOT EXISTS (SELECT 1 FROM aum_objective_tasks z WHERE z.objective_id = o.id
				AND z.status IN ('pending', 'running', 'awaiting_approval')))
		ORDER BY o.id LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OpenRef, error) {
		var o OpenRef
		err := r.Scan(&o.WorkspaceID, &o.ID)
		return o, err
	})
}

// Stats implements ObjectiveStore.
func (s *PGObjectives) Stats(ctx context.Context, ws int) (Stats, error) {
	var st Stats
	var done int
	var doneInterventions int
	err := s.Pool.QueryRow(ctx, `SELECT count(*),
		count(*) FILTER (WHERE status = 'running'),
		count(*) FILTER (WHERE status = 'succeeded'),
		count(*) FILTER (WHERE status = 'failed'),
		count(*) FILTER (WHERE status = 'cancelled'),
		COALESCE(sum(interventions), 0),
		COALESCE(sum(interventions) FILTER (WHERE status = 'succeeded'), 0),
		COALESCE(avg(EXTRACT(EPOCH FROM (finished_at - created_at))) FILTER (WHERE status = 'succeeded'), 0)::float8
		FROM aum_objectives WHERE workspace_id = $1`, ws).
		Scan(&st.Total, &st.Running, &done, &st.Failed, &st.Cancelled, &st.Interventions, &doneInterventions, &st.AvgSeconds)
	if err != nil {
		return Stats{}, err
	}
	st.Succeeded = done
	if done > 0 {
		st.InterventionsPerCompleted = float64(doneInterventions) / float64(done)
	}
	return st, nil
}

// likeEscaper escapes LIKE wildcards so a search matches them literally.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// List implements ObjectiveStore (#949). Every row and every count is
// scoped to the workspace.
func (s *PGObjectives) List(ctx context.Context, ws int, f ListFilter) ([]Session, error) {
	limit := f.Limit
	if limit <= 0 || limit > MaxListLimit {
		limit = DefaultListLimit
	}
	const waiting = `EXISTS (SELECT 1 FROM aum_objective_tasks w
		WHERE w.workspace_id = o.workspace_id AND w.objective_id = o.id AND w.status = 'awaiting_approval')`
	rows, err := s.Pool.Query(ctx, `SELECT o.id, o.workspace_id, o.requested_by, o.idempotency_key, o.plan_hash,
		o.title, o.status, o.max_parallel, o.interventions, o.created_at, o.finished_at,
		(o.status = 'running' AND `+waiting+`) AS blocked,
		(SELECT count(*) FROM aum_objective_tasks t
			WHERE t.workspace_id = o.workspace_id AND t.objective_id = o.id AND t.status = 'succeeded')::int,
		(SELECT count(*) FROM aum_objective_tasks t
			WHERE t.workspace_id = o.workspace_id AND t.objective_id = o.id)::int
		FROM aum_objectives o
		WHERE o.workspace_id = $1
		AND ($2::bigint = 0 OR o.requested_by = $2::bigint)
		AND ($3::bigint = 0 OR o.id < $3::bigint)
		AND ($4::text = '' OR o.title ILIKE '%' || $4::text || '%')
		AND CASE $5::text
			WHEN '' THEN true
			WHEN 'blocked' THEN o.status = 'running' AND `+waiting+`
			WHEN 'running' THEN o.status = 'running' AND NOT `+waiting+`
			ELSE o.status = $5::text
		END
		ORDER BY o.id DESC
		LIMIT $6::int`,
		ws, int64(f.RequestedBy), f.Before, likeEscaper.Replace(f.Query), f.Status, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Session, error) {
		var x Session
		o := &x.Objective
		err := r.Scan(&o.ID, &o.WorkspaceID, &o.RequestedBy, &o.Key, &o.PlanHash, &o.Title, &o.Status, &o.MaxParallel,
			&o.Interventions, &o.CreatedAt, &o.FinishedAt, &x.Blocked, &x.StepsDone, &x.StepsTotal)
		return x, err
	})
}

// KeyUsed implements ObjectiveStore.
func (s *PGObjectives) KeyUsed(ctx context.Context, ws int, key string) (used bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM aum_objectives WHERE workspace_id = $1 AND idempotency_key = $2)`,
		ws, key).Scan(&used)
	return used, err
}
