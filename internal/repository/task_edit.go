package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrStaffNotInWorkspace means the chosen assignee is not a staff member of
// the task's workspace.
var ErrStaffNotInWorkspace = errors.New("staff member not in workspace")

// Update changes an open task's details and assignee. Only tasks that are
// assigned or in progress can be edited; ErrTaskClosed otherwise.
func (r *taskRepository) Update(ctx context.Context, workspaceID, id int, staffID int, title, notes, priority string, due *time.Time, needsCheck bool) error {
	var staffOK, updated bool
	err := r.repos.DB.QueryRow(ctx, `
		WITH ok AS (
			SELECT ($3::bigint IS NULL OR EXISTS (
				SELECT 1 FROM staff WHERE id = $3 AND workspace_id = $1)) AS staff_ok
		), upd AS (
			UPDATE tasks
			SET staff_id = $3, title = $4, notes = $5, priority = $6, due_date = $7,
			    needs_check = $8, updated_at = NOW()
			WHERE workspace_id = $1 AND id = $2 AND status IN ('todo', 'in_progress')
			  AND (SELECT staff_ok FROM ok)
			RETURNING id
		)
		SELECT (SELECT staff_ok FROM ok), EXISTS (SELECT 1 FROM upd)
	`, workspaceID, id, nullIfZero(staffID), title, notes, priority, due, needsCheck).Scan(&staffOK, &updated)
	if err != nil {
		return fmt.Errorf("update task: %w", err)
	}
	switch {
	case updated:
		return nil
	case !staffOK:
		return ErrStaffNotInWorkspace
	default:
		return r.missingOrClosed(ctx, workspaceID, id)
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
