package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// TaskFilter narrows a task list. Zero values mean "any".
type TaskFilter struct {
	StaffID int
	// Status is a task status, or "open" for anything not done.
	Status string
	// DoneSince, if set, drops tasks completed before it.
	DoneSince time.Time
}

// TaskRepository methods only see tasks in the given workspace, and only
// assign them to staff in the same workspace.
type TaskRepository interface {
	// Create saves t. It returns ErrNotFound if t.StaffID is not a staff
	// member of t.WorkspaceID.
	Create(ctx context.Context, t domain.Task) (domain.Task, error)
	// List returns tasks: unfinished first, then by due date, priority and age.
	List(ctx context.Context, workspaceID int, f TaskFilter) ([]domain.Task, error)
	// SetStatus moves a task; ErrNotFound if it is not in the workspace.
	SetStatus(ctx context.Context, workspaceID, id int, status string, at time.Time) error
	// Delete removes a task; ErrNotFound if it is not in the workspace.
	Delete(ctx context.Context, workspaceID, id int) error
}

type taskRepository struct {
	repos *Repositories
}

func NewTaskRepository(r *Repositories) TaskRepository {
	return &taskRepository{repos: r}
}

func (r *taskRepository) Create(ctx context.Context, t domain.Task) (domain.Task, error) {
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO tasks (workspace_id, staff_id, title, notes, priority, status, due_date, created_by)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8
		WHERE $2::bigint IS NULL
		   OR EXISTS (SELECT 1 FROM staff WHERE id = $2 AND workspace_id = $1)
		RETURNING id, created_at
	`, t.WorkspaceID, nullIfZero(t.StaffID), t.Title, t.Notes, t.Priority, t.Status,
		t.DueDate, nullIfZero(t.CreatedBy),
	).Scan(&t.ID, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Task{}, ErrNotFound
	}
	if err != nil {
		return domain.Task{}, fmt.Errorf("create task: %w", err)
	}
	return t, nil
}

func (r *taskRepository) List(ctx context.Context, workspaceID int, f TaskFilter) ([]domain.Task, error) {
	var doneSince any
	if !f.DoneSince.IsZero() {
		doneSince = f.DoneSince
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT t.id, t.workspace_id, COALESCE(t.staff_id, 0),
		       COALESCE(concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), s.last_name), ''),
		       t.title, t.notes, t.priority, t.status, t.due_date,
		       COALESCE(t.created_by, 0), t.created_at, t.completed_at
		FROM tasks t
		LEFT JOIN staff s ON s.id = t.staff_id
		WHERE t.workspace_id = $1
		  AND ($2 = 0 OR t.staff_id = $2)
		  AND ($3 = '' OR ($3 = 'open' AND t.status <> 'done') OR t.status = $3)
		  AND ($4::timestamptz IS NULL OR t.status <> 'done' OR t.completed_at >= $4)
		ORDER BY t.status = 'done', t.status <> 'in_progress',
		         t.due_date NULLS LAST,
		         array_position(ARRAY['critical','high','medium','low'], t.priority),
		         t.completed_at DESC NULLS LAST, t.created_at, t.id
	`, workspaceID, f.StaffID, f.Status, doneSince)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	var out []domain.Task
	for rows.Next() {
		var t domain.Task
		if err := rows.Scan(&t.ID, &t.WorkspaceID, &t.StaffID, &t.StaffName,
			&t.Title, &t.Notes, &t.Priority, &t.Status, &t.DueDate,
			&t.CreatedBy, &t.CreatedAt, &t.CompletedAt); err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *taskRepository) SetStatus(ctx context.Context, workspaceID, id int, status string, at time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE tasks
		SET status = $3,
		    completed_at = CASE WHEN $3 = 'done' THEN COALESCE(completed_at, $4) END,
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
	`, id, workspaceID, status, at)
	if err != nil {
		return fmt.Errorf("set task status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *taskRepository) Delete(ctx context.Context, workspaceID, id int) error {
	tag, err := r.repos.DB.Exec(ctx, `DELETE FROM tasks WHERE id = $1 AND workspace_id = $2`, id, workspaceID)
	if err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func nullIfZero(n int) any {
	if n == 0 {
		return nil
	}
	return n
}
