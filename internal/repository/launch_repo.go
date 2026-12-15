package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Launch guide errors.
var (
	// ErrLaunchForbidden means the user is not an owner or admin of the
	// workspace.
	ErrLaunchForbidden = errors.New("only owners and admins can do that")
	// ErrLaunchUnfinished means the weekly review needs all seven days done.
	ErrLaunchUnfinished = errors.New("finish all seven days first")
	// ErrLaunchReviewed means the decision was already recorded; it is
	// recorded once, so a retry changes nothing.
	ErrLaunchReviewed = errors.New("the weekly review is already recorded")
)

// LaunchSeed is one day's task, made when a guide is started. It is due on
// the guide's start date plus Day-1.
type LaunchSeed struct {
	Day   int
	Title string
}

// LaunchFollowUp is the task made at the weekly review.
type LaunchFollowUp struct {
	Title string
	Notes string
	Due   time.Time
}

// LaunchRepository stores seven-day launch guides. Every method is scoped
// to one workspace. Each day is a row in tasks, so the board, My Day and
// the guide always show the same status, due date and notes.
type LaunchRepository interface {
	// Start returns the workspace's open guide, making it and any missing
	// day tasks. Calling it again changes nothing that exists, so retries
	// never duplicate a task. ErrLaunchForbidden unless userID is an owner
	// or admin of the workspace.
	Start(ctx context.Context, workspaceID, userID int, start time.Time, seeds []LaunchSeed) (domain.LaunchGuide, error)
	// Latest returns the newest guide with its steps ordered by day;
	// ErrNotFound when there is none.
	Latest(ctx context.Context, workspaceID int) (domain.LaunchGuide, []domain.LaunchStep, error)
	// SetNotes saves a day's notes on its task; ErrNotFound.
	SetNotes(ctx context.Context, workspaceID, guideID, day int, notes string) error
	// Reschedule gives the unfinished days of the open guide new due dates,
	// one per day starting at today, in order. It says how many changed and
	// never makes tasks.
	Reschedule(ctx context.Context, workspaceID, guideID int, today time.Time) (int, error)
	// Review records the outcome and decision once, after all seven days
	// are done, and makes followUp (if any) in the same transaction.
	Review(ctx context.Context, workspaceID, guideID, userID int, outcome, decision, note string, followUp *LaunchFollowUp) error
}

type launchRepository struct{ repos *Repositories }

func NewLaunchRepository(r *Repositories) LaunchRepository { return &launchRepository{repos: r} }

const launchManagerSQL = `SELECT EXISTS (SELECT 1 FROM workspace_members
	WHERE workspace_id = $1 AND user_id = $2 AND role IN ('owner', 'admin'))`

const launchGuideColumns = `g.id, g.workspace_id, g.start_date, g.outcome, COALESCE(g.decision, ''),
	g.decision_note, g.reviewed_at, COALESCE(g.review_task_id, 0)`

func scanLaunchGuide(row interface{ Scan(...any) error }) (domain.LaunchGuide, error) {
	var g domain.LaunchGuide
	err := row.Scan(&g.ID, &g.WorkspaceID, &g.StartDate, &g.Outcome, &g.Decision, &g.DecisionNote, &g.ReviewedAt, &g.ReviewTaskID)
	return g, err
}

func (r *launchRepository) Start(ctx context.Context, workspaceID, userID int, start time.Time, seeds []LaunchSeed) (domain.LaunchGuide, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return domain.LaunchGuide{}, err
	}
	defer tx.Rollback(ctx)

	var manager bool
	if err := tx.QueryRow(ctx, launchManagerSQL, workspaceID, userID).Scan(&manager); err != nil {
		return domain.LaunchGuide{}, fmt.Errorf("check launch role: %w", err)
	}
	if !manager {
		return domain.LaunchGuide{}, ErrLaunchForbidden
	}
	// One open guide per workspace: a second start waits for the first and
	// then finds its guide.
	if _, err := tx.Exec(ctx, `INSERT INTO launch_guides (workspace_id, start_date, created_by)
		VALUES ($1, $2, $3) ON CONFLICT (workspace_id) WHERE decision IS NULL DO NOTHING`,
		workspaceID, start, userID); err != nil {
		return domain.LaunchGuide{}, fmt.Errorf("create launch guide: %w", err)
	}
	g, err := scanLaunchGuide(tx.QueryRow(ctx, `SELECT `+launchGuideColumns+` FROM launch_guides g
		WHERE g.workspace_id = $1 AND g.decision IS NULL FOR UPDATE`, workspaceID))
	if err != nil {
		return domain.LaunchGuide{}, fmt.Errorf("read launch guide: %w", err)
	}
	for _, s := range seeds {
		// A day that already has a task keeps it, with its owner, due
		// date, status and notes.
		if _, err := tx.Exec(ctx, `
			WITH t AS (
				INSERT INTO tasks (workspace_id, title, notes, priority, status, due_date, created_by)
				SELECT $1, $4, '', 'medium', 'todo', $5::date + ($3::int - 1), $6
				WHERE NOT EXISTS (SELECT 1 FROM launch_guide_steps WHERE guide_id = $2 AND day = $3::int)
				RETURNING id)
			INSERT INTO launch_guide_steps (guide_id, workspace_id, day, task_id)
			SELECT $2, $1, $3::int, id FROM t`,
			workspaceID, g.ID, s.Day, s.Title, g.StartDate, userID); err != nil {
			return domain.LaunchGuide{}, fmt.Errorf("create launch task: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.LaunchGuide{}, err
	}
	return g, nil
}

func (r *launchRepository) Latest(ctx context.Context, workspaceID int) (domain.LaunchGuide, []domain.LaunchStep, error) {
	g, err := scanLaunchGuide(r.repos.DB.QueryRow(ctx, `SELECT `+launchGuideColumns+` FROM launch_guides g
		WHERE g.workspace_id = $1 ORDER BY g.id DESC LIMIT 1`, workspaceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.LaunchGuide{}, nil, ErrNotFound
	}
	if err != nil {
		return domain.LaunchGuide{}, nil, fmt.Errorf("read launch guide: %w", err)
	}
	rows, err := r.repos.DB.Query(ctx, `SELECT s.day, s.task_id, t.status, t.notes, t.due_date
		FROM launch_guide_steps s
		JOIN tasks t ON t.id = s.task_id AND t.workspace_id = s.workspace_id
		WHERE s.guide_id = $1 AND s.workspace_id = $2 ORDER BY s.day`, g.ID, workspaceID)
	if err != nil {
		return domain.LaunchGuide{}, nil, fmt.Errorf("read launch steps: %w", err)
	}
	defer rows.Close()
	var steps []domain.LaunchStep
	for rows.Next() {
		var s domain.LaunchStep
		if err := rows.Scan(&s.Day, &s.TaskID, &s.Status, &s.Notes, &s.Due); err != nil {
			return domain.LaunchGuide{}, nil, err
		}
		steps = append(steps, s)
	}
	return g, steps, rows.Err()
}

func (r *launchRepository) SetNotes(ctx context.Context, workspaceID, guideID, day int, notes string) error {
	tag, err := r.repos.DB.Exec(ctx, `UPDATE tasks t SET notes = $4, updated_at = NOW()
		FROM launch_guide_steps s
		WHERE s.guide_id = $1 AND s.workspace_id = $2 AND s.day = $3::int
		  AND t.id = s.task_id AND t.workspace_id = $2`, guideID, workspaceID, day, notes)
	if err != nil {
		return fmt.Errorf("save launch notes: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *launchRepository) Reschedule(ctx context.Context, workspaceID, guideID int, today time.Time) (int, error) {
	tag, err := r.repos.DB.Exec(ctx, `
		WITH pending AS (
			SELECT s.task_id, (row_number() OVER (ORDER BY s.day) - 1)::int AS k
			FROM launch_guide_steps s
			JOIN tasks t ON t.id = s.task_id AND t.workspace_id = s.workspace_id
			JOIN launch_guides g ON g.id = s.guide_id AND g.workspace_id = s.workspace_id
			WHERE s.guide_id = $1 AND s.workspace_id = $2 AND g.decision IS NULL AND t.status NOT IN ('done', 'cancelled', 'submitted'))
		UPDATE tasks t SET due_date = $3::date + pending.k, updated_at = NOW()
		FROM pending
		WHERE t.id = pending.task_id AND t.workspace_id = $2 AND t.due_date IS DISTINCT FROM ($3::date + pending.k)`,
		guideID, workspaceID, today)
	if err != nil {
		return 0, fmt.Errorf("reschedule launch: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func (r *launchRepository) Review(ctx context.Context, workspaceID, guideID, userID int, outcome, decision, note string, followUp *LaunchFollowUp) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var manager bool
	if err := tx.QueryRow(ctx, launchManagerSQL, workspaceID, userID).Scan(&manager); err != nil {
		return fmt.Errorf("check launch role: %w", err)
	}
	if !manager {
		return ErrLaunchForbidden
	}
	var decided bool
	err = tx.QueryRow(ctx, `SELECT decision IS NOT NULL FROM launch_guides
		WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, guideID, workspaceID).Scan(&decided)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock launch guide: %w", err)
	}
	if decided {
		return ErrLaunchReviewed
	}
	var done int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM launch_guide_steps s
		JOIN tasks t ON t.id = s.task_id AND t.workspace_id = s.workspace_id
		WHERE s.guide_id = $1 AND s.workspace_id = $2 AND t.status = 'done'`, guideID, workspaceID).Scan(&done); err != nil {
		return fmt.Errorf("count launch steps: %w", err)
	}
	if done < domain.LaunchDays {
		return ErrLaunchUnfinished
	}
	var taskID *int
	if followUp != nil {
		var id int
		if err := tx.QueryRow(ctx, `INSERT INTO tasks (workspace_id, title, notes, priority, status, due_date, created_by)
			VALUES ($1, $2, $3, 'medium', 'todo', $4, $5) RETURNING id`,
			workspaceID, followUp.Title, followUp.Notes, followUp.Due, userID).Scan(&id); err != nil {
			return fmt.Errorf("create review task: %w", err)
		}
		taskID = &id
	}
	if _, err := tx.Exec(ctx, `UPDATE launch_guides SET outcome = $3, decision = $4, decision_note = $5,
		reviewed_by = $6, reviewed_at = NOW(), review_task_id = $7
		WHERE id = $1 AND workspace_id = $2`, guideID, workspaceID, outcome, decision, note, userID, taskID); err != nil {
		return fmt.Errorf("record launch review: %w", err)
	}
	return tx.Commit(ctx)
}
