package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// TaskFilter narrows a task list. Zero values mean "any".
type TaskFilter struct {
	Kind    string
	StaffID int
	// Status is a task status, or "open" for anything not done or
	// cancelled.
	Status string
	// DoneSince, if set, drops tasks completed or cancelled before it.
	DoneSince time.Time
	// Query, if set, keeps tasks whose title or notes contain it.
	Query string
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
	// A cancelled task can only be reopened (status todo); anything else
	// returns ErrTaskClosed.
	SetStatus(ctx context.Context, workspaceID, id int, status string, at time.Time) error
	// Cancel calls off an unfinished task with a reason. ErrNotFound if it
	// is not in the workspace, ErrTaskClosed if it is done or cancelled.
	Cancel(ctx context.Context, workspaceID, id int, reason string, at time.Time) error
	// Get returns one task; ErrNotFound if it is not in the workspace.
	Get(ctx context.Context, workspaceID, id int) (domain.Task, error)
	// Delete removes a task; ErrNotFound if it is not in the workspace.
	Delete(ctx context.Context, workspaceID, id int) error
	// Check approves submitted work (done, dated when it was handed in, so
	// a late check does not make the work late) or sends it back (in progress,
	// with note). ErrNotFound; ErrTaskClosed if it isn't waiting.
	Check(ctx context.Context, workspaceID, id int, approve bool, note string, by int, at time.Time) error
	// IssuesFor groups the requested tasks' issues by parent task ID.
	IssuesFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskIssue, error)
	AddIssue(ctx context.Context, workspaceID, taskID int, title string) error
	SetIssueResolved(ctx context.Context, workspaceID, taskID, issueID int, resolved bool) error
	// DeleteIssue removes an issue from a task that is still open.
	DeleteIssue(ctx context.Context, workspaceID, taskID, issueID int) error
	// Update edits an open task (assigned or in progress). It returns
	// ErrStaffNotInWorkspace for an assignee from elsewhere, ErrNotFound
	// or ErrTaskClosed.
	Update(ctx context.Context, t domain.Task) error
	// SpawnNext creates the next occurrence of a finished or cancelled
	// repeating task, due on due with repeatDay as its Task.RepeatDay, at
	// most once per task. It returns the new task's ID, or 0 if there was
	// nothing to create. The new task is unassigned if the person is no
	// longer active.
	SpawnNext(ctx context.Context, workspaceID, id int, due time.Time, repeatDay int) (int, error)
	// CommentsFor groups the requested tasks' comments by task, oldest first.
	CommentsFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskComment, error)
	// AddComment adds a comment to a task in the workspace; ErrNotFound.
	AddComment(ctx context.Context, workspaceID, taskID, userID int, author, body string) error
	// AssignMany reassigns the open tasks among ids (0 unassigns) and says
	// how many changed; ErrStaffNotInWorkspace for staff from elsewhere.
	AssignMany(ctx context.Context, workspaceID int, ids []int, staffID int) (int, error)
	// StaffIDForUser returns a user's staff record in the workspace, or 0.
	StaffIDForUser(ctx context.Context, workspaceID, userID int, email string) (int, error)
}

// ErrTaskClosed means the task is done or cancelled, so the change does
// not apply.
var ErrTaskClosed = errors.New("task is closed")

type taskRepository struct {
	repos *Repositories
}

func NewTaskRepository(r *Repositories) TaskRepository {
	return &taskRepository{repos: r}
}

func (r *taskRepository) Create(ctx context.Context, t domain.Task) (domain.Task, error) {
	if t.Kind == "" {
		t.Kind = domain.TaskKindWork
	}
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO tasks (workspace_id, staff_id, title, notes, priority, status, due_date, created_by, kind, plan_id, needs_check, repeat)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
		WHERE ($2::bigint IS NULL
		   OR EXISTS (SELECT 1 FROM staff WHERE id = $2 AND workspace_id = $1))
		  AND ($10::bigint IS NULL
		   OR EXISTS (SELECT 1 FROM improvement_plans WHERE id = $10 AND workspace_id = $1))
		RETURNING id, created_at
	`, t.WorkspaceID, nullIfZero(t.StaffID), t.Title, t.Notes, t.Priority, t.Status,
		t.DueDate, nullIfZero(t.CreatedBy), t.Kind, nullIfZero(t.PlanID), t.NeedsCheck, t.Repeat,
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
	query := ""
	if q := strings.TrimSpace(f.Query); q != "" {
		query = likePattern(q)
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		LEFT JOIN staff s ON s.id = t.staff_id
		WHERE t.workspace_id = $1
		  AND ($2 = 0 OR t.staff_id = $2)
		  AND ($3 = '' OR ($3 = 'open' AND t.status IN ('todo', 'in_progress', 'submitted')) OR t.status = $3)
		  AND ($4::timestamptz IS NULL OR t.status IN ('todo', 'in_progress', 'submitted')
		       OR COALESCE(t.completed_at, t.cancelled_at) >= $4)
		  AND ($6::text = '' OR t.kind = $6)
		  AND ($5::text = '' OR t.title ILIKE $5 ESCAPE '\' OR t.notes ILIKE $5 ESCAPE '\')
		ORDER BY t.status IN ('done', 'cancelled'), t.status = 'cancelled', t.status <> 'in_progress',
		         t.due_date NULLS LAST,
		         array_position(ARRAY['critical','high','medium','low'], t.priority),
		         t.completed_at DESC NULLS LAST, t.created_at, t.id
	`, workspaceID, f.StaffID, f.Status, doneSince, query, f.Kind)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	var out []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// taskColumns are the columns scanTask reads, from tasks t LEFT JOIN staff s.
const taskColumns = `t.id, t.workspace_id, COALESCE(t.staff_id, 0),
		       COALESCE(concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), NULLIF(s.last_name, '')), ''),
		       t.title, t.notes, t.priority, t.status, t.due_date,
		       COALESCE(t.created_by, 0), t.created_at, t.completed_at,
		       t.kind, COALESCE(t.plan_id, 0), t.cancel_reason,
		       t.needs_check, t.submitted_at, t.check_note, t.repeat, COALESCE(t.repeat_day, 0), COALESCE(t.pickup_order_id, 0)`

func scanTask(row interface{ Scan(...any) error }) (domain.Task, error) {
	var t domain.Task
	if err := row.Scan(&t.ID, &t.WorkspaceID, &t.StaffID, &t.StaffName,
		&t.Title, &t.Notes, &t.Priority, &t.Status, &t.DueDate,
		&t.CreatedBy, &t.CreatedAt, &t.CompletedAt,
		&t.Kind, &t.PlanID, &t.CancelReason,
		&t.NeedsCheck, &t.SubmittedAt, &t.CheckNote, &t.Repeat, &t.RepeatDay, &t.PickupOrderID); err != nil {
		return domain.Task{}, fmt.Errorf("scan task: %w", err)
	}
	return t, nil
}

func (r *taskRepository) Get(ctx context.Context, workspaceID, id int) (domain.Task, error) {
	t, err := scanTask(r.repos.DB.QueryRow(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		LEFT JOIN staff s ON s.id = t.staff_id
		WHERE t.workspace_id = $1 AND t.id = $2`, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Task{}, ErrNotFound
	}
	return t, err
}

func (r *taskRepository) SetStatus(ctx context.Context, workspaceID, id int, status string, at time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE tasks
		SET status = CASE WHEN $3 = 'done' AND needs_check THEN 'submitted' ELSE $3 END,
		    completed_at = CASE WHEN $3 = 'done' AND NOT needs_check THEN COALESCE(completed_at, $4) END,
		    submitted_at = CASE WHEN $3 = 'done' AND needs_check THEN $4 END,
		    cancelled_at = NULL,
		    cancel_reason = '',
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
		  AND (status <> 'cancelled' OR $3 = 'todo')
		  AND status <> 'submitted'
	`, id, workspaceID, status, at)
	if err != nil {
		return fmt.Errorf("set task status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.missingOrClosed(ctx, workspaceID, id)
	}
	return nil
}

func (r *taskRepository) Cancel(ctx context.Context, workspaceID, id int, reason string, at time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE tasks
		SET status = 'cancelled', cancelled_at = $3, cancel_reason = $4,
		    completed_at = NULL, updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND status IN ('todo', 'in_progress')
	`, id, workspaceID, at, reason)
	if err != nil {
		return fmt.Errorf("cancel task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.missingOrClosed(ctx, workspaceID, id)
	}
	return nil
}

// missingOrClosed explains why an update changed nothing.
func (r *taskRepository) missingOrClosed(ctx context.Context, workspaceID, id int) error {
	var exists bool
	if err := r.repos.DB.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1 AND workspace_id = $2)`,
		id, workspaceID).Scan(&exists); err != nil {
		return fmt.Errorf("check task: %w", err)
	}
	if exists {
		return ErrTaskClosed
	}
	return ErrNotFound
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

func (r *taskRepository) Check(ctx context.Context, workspaceID, id int, approve bool, note string, by int, at time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE tasks
		SET status = CASE WHEN $3 THEN 'done' ELSE 'in_progress' END,
		    completed_at = CASE WHEN $3 THEN COALESCE(submitted_at, $6::timestamptz) END,
		    submitted_at = NULL,
		    checked_by = $5, checked_at = $6,
		    check_note = CASE WHEN $3 THEN '' ELSE $4 END,
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND status = 'submitted'
	`, id, workspaceID, approve, note, nullIfZero(by), at)
	if err != nil {
		return fmt.Errorf("check task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.missingOrClosed(ctx, workspaceID, id)
	}
	return nil
}
