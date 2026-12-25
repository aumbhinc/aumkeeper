package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrStaffNotInWorkspace means the chosen assignee is not a staff member of
// the task's workspace.
var ErrStaffNotInWorkspace = errors.New("staff member not in workspace")

// Update changes an open task's details and assignee. Only tasks that are
// assigned or in progress can be edited; ErrTaskClosed otherwise. A new due
// date or repeat starts a new day of the month, so the kept one is dropped.
func (r *taskRepository) Update(ctx context.Context, t domain.Task) error {
	var staffOK, updated bool
	err := r.repos.DB.QueryRow(ctx, `
		WITH ok AS (
			SELECT ($3::bigint IS NULL OR EXISTS (
				SELECT 1 FROM staff WHERE id = $3 AND workspace_id = $1)) AS staff_ok
		), upd AS (
			UPDATE tasks
			SET staff_id = $3, title = $4, notes = $5, priority = $6, due_date = $7,
			    needs_check = $8, repeat = $9, updated_at = NOW(),
			    repeat_day = CASE WHEN due_date IS NOT DISTINCT FROM $7::date AND repeat = $9 THEN repeat_day END
			WHERE workspace_id = $1 AND id = $2 AND status IN ('todo', 'in_progress')
			  AND (SELECT staff_ok FROM ok)
			RETURNING id
		)
		SELECT (SELECT staff_ok FROM ok), EXISTS (SELECT 1 FROM upd)
	`, t.WorkspaceID, t.ID, nullIfZero(t.StaffID), t.Title, t.Notes, t.Priority, t.DueDate, t.NeedsCheck, t.Repeat).Scan(&staffOK, &updated)
	if err != nil {
		return fmt.Errorf("update task: %w", err)
	}
	switch {
	case updated:
		return nil
	case !staffOK:
		return ErrStaffNotInWorkspace
	default:
		return r.missingOrClosed(ctx, t.WorkspaceID, t.ID)
	}
}

// StaffIDForUser returns the staff record of a signed-in user: the one
// linked to them, or else an active unlinked record with their email (the
// same match My Day uses). It returns 0 when they have no staff record.
func (r *taskRepository) StaffIDForUser(ctx context.Context, workspaceID, userID int, email string) (int, error) {
	var id int
	err := r.repos.DB.QueryRow(ctx, `
		SELECT id FROM staff
		WHERE workspace_id = $1
		  AND (user_id = $2 OR (user_id IS NULL AND $3 <> '' AND lower(email) = lower($3) AND status = 'active'))
		ORDER BY (user_id = $2) DESC NULLS LAST, id
		LIMIT 1
	`, workspaceID, userID, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("staff for user: %w", err)
	}
	return id, nil
}

func (r *taskRepository) SpawnNext(ctx context.Context, workspaceID, id int, due time.Time, repeatDay int) (int, error) {
	var next int
	err := r.repos.DB.QueryRow(ctx, `
		WITH src AS (
			UPDATE tasks SET repeat_spawned = TRUE
			WHERE workspace_id = $1 AND id = $2 AND repeat <> '' AND NOT repeat_spawned
			  AND status IN ('done', 'cancelled')
			RETURNING workspace_id, staff_id, title, notes, priority, created_by, kind, needs_check, repeat
		)
		INSERT INTO tasks (workspace_id, staff_id, title, notes, priority, status, due_date, created_by, kind, needs_check, repeat, repeat_day)
		SELECT workspace_id,
		       (SELECT st.id FROM staff st WHERE st.id = src.staff_id
		          AND COALESCE(NULLIF(st.status, ''), 'active') = 'active'),
		       title, notes, priority, 'todo', $3, created_by, kind, needs_check, repeat, $4
		FROM src
		RETURNING id
	`, workspaceID, id, due, nullIfZero(repeatDay)).Scan(&next)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("spawn repeating task: %w", err)
	}
	return next, nil
}
