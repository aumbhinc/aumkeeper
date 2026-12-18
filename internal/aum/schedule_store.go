package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGSchedules keeps recurring objectives in Postgres
// (aum_objective_schedules). Every statement filters by workspace except
// Due, which only names schedules for the worker.
type PGSchedules struct {
	Pool *pgxpool.Pool
	// Fallback is the zone for a business that has not set one
	// (config.Location()); nil means UTC.
	Fallback *time.Location
}

// NewPGSchedules returns a store on pool.
func NewPGSchedules(pool *pgxpool.Pool, fallback *time.Location) *PGSchedules {
	return &PGSchedules{Pool: pool, Fallback: fallback}
}

var _ ScheduleStore = (*PGSchedules)(nil)

const scheduleColumns = `s.id, s.workspace_id, s.created_by, s.title, s.plan, s.frequency, s.weekdays, s.at_minute,
	s.time_zone, s.next_run_at, s.last_run_at, s.last_objective_id, s.paused, s.note, s.created_at, s.updated_at`

// scanSchedule reads scheduleColumns and then extra.
func scanSchedule(row pgx.Row, extra ...any) (Schedule, rule, error) {
	var s Schedule
	var plan []byte
	var freq string
	var ru rule
	dest := append([]any{&s.ID, &s.WorkspaceID, &s.CreatedBy, &s.Title, &plan, &freq, &ru.mask, &ru.minute,
		&s.TimeZone, &s.NextRunAt, &s.LastRunAt, &s.LastObjectiveID, &s.Paused, &s.Note, &s.CreatedAt, &s.UpdatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Schedule{}, rule{}, ErrNotFound
		}
		return Schedule{}, rule{}, err
	}
	if err := json.Unmarshal(plan, &s.Plan); err != nil {
		return Schedule{}, rule{}, fmt.Errorf("schedule %d plan: %w", s.ID, err)
	}
	ru.weekly = freq == FrequencyWeekly
	s.Recurrence = ru.recurrence()
	return s, ru, nil
}

// Create implements ScheduleStore.
func (s *PGSchedules) Create(ctx context.Context, ws, actorID int, p Plan, r Recurrence, now time.Time) (Schedule, error) {
	ru, err := r.parse()
	if err != nil {
		return Schedule{}, err
	}
	plan, err := json.Marshal(p)
	if err != nil {
		return Schedule{}, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Schedule{}, err
	}
	defer tx.Rollback(ctx)

	// The membership row is held so a removal or a change of role cannot
	// commit between the check and the insert.
	var role string
	err = tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR SHARE`,
		ws, actorID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, ErrDenied
	}
	if err != nil {
		return Schedule{}, err
	}
	if !isManager(role) {
		return Schedule{}, ErrDenied
	}
	// The business row is held for update so two creations cannot both
	// pass the count.
	var zone string
	var count int
	err = tx.QueryRow(ctx, `SELECT w.time_zone,
		(SELECT count(*) FROM aum_objective_schedules WHERE workspace_id = w.id)
		FROM workspaces w WHERE w.id = $1 FOR NO KEY UPDATE`, ws).Scan(&zone, &count)
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, ErrDenied
	}
	if err != nil {
		return Schedule{}, err
	}
	if count >= MaxSchedules {
		return Schedule{}, &PlanError{Message: fmt.Sprintf("A business can keep up to %d schedules.", MaxSchedules)}
	}
	loc := businessLocation(zone, s.Fallback)
	freq := FrequencyDaily
	if ru.weekly {
		freq = FrequencyWeekly
	}
	sc, _, err := scanSchedule(tx.QueryRow(ctx, `INSERT INTO aum_objective_schedules AS s
		(workspace_id, created_by, title, plan, frequency, weekdays, at_minute, time_zone, next_run_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)
		RETURNING `+scheduleColumns,
		ws, actorID, p.Title, plan, freq, ru.mask, ru.minute, loc.String(), ru.next(now, loc), now))
	if err != nil {
		return Schedule{}, err
	}
	return sc, tx.Commit(ctx)
}

// Get implements ScheduleStore.
func (s *PGSchedules) Get(ctx context.Context, ws int, id int64) (Schedule, error) {
	sc, _, err := scanSchedule(s.Pool.QueryRow(ctx, `SELECT `+scheduleColumns+` FROM aum_objective_schedules s
		WHERE s.workspace_id = $1 AND s.id = $2`, ws, id))
	return sc, err
}

// List implements ScheduleStore.
func (s *PGSchedules) List(ctx context.Context, ws int) ([]Schedule, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+scheduleColumns+` FROM aum_objective_schedules s
		WHERE s.workspace_id = $1 ORDER BY s.id`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, _, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// SetPaused implements ScheduleStore. Resuming moves the next run to the
// first one after now, in the business's time zone as it is now, and
// clears the note.
func (s *PGSchedules) SetPaused(ctx context.Context, ws int, id int64, paused bool, now time.Time) (Schedule, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Schedule{}, err
	}
	defer tx.Rollback(ctx)
	var zone string
	sc, ru, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleColumns+`, w.time_zone
		FROM aum_objective_schedules s JOIN workspaces w ON w.id = s.workspace_id
		WHERE s.workspace_id = $1 AND s.id = $2 FOR UPDATE OF s`, ws, id), &zone)
	if err != nil {
		return Schedule{}, err
	}
	if sc.Paused == paused {
		return sc, tx.Commit(ctx)
	}
	if paused {
		sc, _, err = scanSchedule(tx.QueryRow(ctx, `UPDATE aum_objective_schedules s SET paused = true, updated_at = $3
			WHERE s.workspace_id = $1 AND s.id = $2 RETURNING `+scheduleColumns, ws, id, now))
	} else {
		loc := businessLocation(zone, s.Fallback)
		sc, _, err = scanSchedule(tx.QueryRow(ctx, `UPDATE aum_objective_schedules s
			SET paused = false, note = '', next_run_at = $3, time_zone = $4, updated_at = $5
			WHERE s.workspace_id = $1 AND s.id = $2 RETURNING `+scheduleColumns,
			ws, id, ru.next(now, loc), loc.String(), now))
	}
	if err != nil {
		return Schedule{}, err
	}
	return sc, tx.Commit(ctx)
}

// Delete implements ScheduleStore.
func (s *PGSchedules) Delete(ctx context.Context, ws int, id int64) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM aum_objective_schedules WHERE workspace_id = $1 AND id = $2`, ws, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Due implements ScheduleStore.
func (s *PGSchedules) Due(ctx context.Context, now time.Time, limit int) ([]ScheduleRef, error) {
	rows, err := s.Pool.Query(ctx, `SELECT workspace_id, id FROM aum_objective_schedules
		WHERE NOT paused AND next_run_at <= $1 ORDER BY next_run_at, id LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScheduleRef
	for rows.Next() {
		var r ScheduleRef
		if err := rows.Scan(&r.WorkspaceID, &r.ID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunDue implements ScheduleStore. The business's row is held in key-share
// mode, without waiting, next to the schedule's: a business being deleted
// is skipped, and its deletion waits for this transaction instead of
// waiting on a lock while the run's objective waits on the deletion.
func (s *PGSchedules) RunDue(ctx context.Context, ws int, id int64, now time.Time,
	run func(context.Context, Schedule) (RunOutcome, error)) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var zone string
	sc, ru, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleColumns+`, w.time_zone
		FROM aum_objective_schedules s JOIN workspaces w ON w.id = s.workspace_id
		WHERE s.workspace_id = $1 AND s.id = $2 AND NOT s.paused AND s.next_run_at <= $3
		FOR UPDATE OF s SKIP LOCKED FOR KEY SHARE OF w SKIP LOCKED`, ws, id, now), &zone)
	if errors.Is(err, ErrNotFound) {
		return false, nil // run by another worker, paused, deleted or not due
	}
	if err != nil {
		return false, err
	}
	out, err := run(ctx, sc)
	if err != nil {
		return false, err
	}
	if out.Pause {
		_, err = tx.Exec(ctx, `UPDATE aum_objective_schedules SET paused = true, note = $3, updated_at = $4
			WHERE workspace_id = $1 AND id = $2`, ws, id, out.Note, now)
	} else {
		// The next run is the first after now, so runs missed while no
		// worker ran are not made up one after another.
		loc := businessLocation(zone, s.Fallback)
		next := ru.next(now, loc)
		if out.ObjectiveID > 0 {
			_, err = tx.Exec(ctx, `UPDATE aum_objective_schedules
				SET next_run_at = $3, time_zone = $4, last_run_at = $5, last_objective_id = $6, note = '', updated_at = $5
				WHERE workspace_id = $1 AND id = $2`, ws, id, next, loc.String(), now, out.ObjectiveID)
		} else {
			_, err = tx.Exec(ctx, `UPDATE aum_objective_schedules
				SET next_run_at = $3, time_zone = $4, note = $5, updated_at = $6
				WHERE workspace_id = $1 AND id = $2`, ws, id, next, loc.String(), out.Note, now)
		}
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
