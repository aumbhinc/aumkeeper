package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

func SaveStartupPlan(ctx context.Context, r *Repositories, workspaceID, userID int, title string, tasks []string) (int, error) {
	title = strings.TrimSpace(title)
	if len(title) == 0 || len(title) > 200 || len(tasks) == 0 || len(tasks) > 30 {
		return 0, fmt.Errorf("invalid startup plan")
	}
	for _, task := range tasks {
		if len(strings.TrimSpace(task)) == 0 || len(task) > 500 {
			return 0, fmt.Errorf("invalid startup task")
		}
	}
	payload, err := json.Marshal(tasks)
	if err != nil {
		return 0, err
	}
	var id int
	err = r.DB.QueryRow(ctx, `INSERT INTO startup_plans (workspace_id, created_by, title, proposed_tasks)
		SELECT $1, $2, $3, $4::jsonb WHERE EXISTS
		(SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner')
		RETURNING id`, workspaceID, userID, title, string(payload)).Scan(&id)
	return id, err
}

func ApproveStartupPlan(ctx context.Context, r *Repositories, workspaceID, userID, planID int) error {
	tag, err := r.DB.Exec(ctx, `UPDATE startup_plans SET status = 'approved', approved_by = $2, approved_at = NOW()
		WHERE workspace_id = $1 AND id = $3 AND status = 'draft' AND EXISTS
		(SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner')`, workspaceID, userID, planID)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return err
}

func ExecuteStartupPlan(ctx context.Context, r *Repositories, workspaceID, userID, planID int) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE startup_plans SET status = 'executed', executed_at = NOW()
		WHERE workspace_id = $1 AND id = $3 AND status = 'approved' AND EXISTS
		(SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner')`, workspaceID, userID, planID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	_, err = tx.Exec(ctx, `INSERT INTO tasks (workspace_id, title, created_by)
		SELECT p.workspace_id, t.title, $2 FROM startup_plans p
		CROSS JOIN LATERAL jsonb_array_elements_text(p.proposed_tasks) AS t(title)
		WHERE p.workspace_id = $1 AND p.id = $3`, workspaceID, userID, planID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PlanTask is a task made from a business plan check.
type PlanTask struct{ Title, Notes string }

// StartPlanTasks records a business plan and creates its tasks in one
// transaction, for the workspace owner who confirmed it. The confirmation
// is the approval, so the plan is stored as executed. token is the
// confirmation form's one-time key: repeating it returns the plan it made
// the first time (created is false) and creates no tasks. A user who is
// not an owner of workspaceID gets ErrNotFound and nothing is saved.
func StartPlanTasks(ctx context.Context, r *Repositories, workspaceID, userID int, token, title string, tasks []PlanTask) (planID int, created bool, err error) {
	title = strings.TrimSpace(title)
	if token == "" || len(token) > 64 || title == "" || utf8.RuneCountInString(title) > 200 || len(tasks) == 0 || len(tasks) > 30 {
		return 0, false, fmt.Errorf("invalid plan tasks")
	}
	titles := make([]string, len(tasks))
	for i, t := range tasks {
		if strings.TrimSpace(t.Title) == "" || utf8.RuneCountInString(t.Title) > 200 || utf8.RuneCountInString(t.Notes) > 2000 {
			return 0, false, fmt.Errorf("invalid plan task")
		}
		titles[i] = t.Title
	}
	payload, err := json.Marshal(titles)
	if err != nil {
		return 0, false, err
	}
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `INSERT INTO startup_plans (workspace_id, created_by, title, proposed_tasks, status, approved_by, approved_at, executed_at, client_token)
		SELECT $1, $2, $3, $4::jsonb, 'executed', $2, NOW(), NOW(), $5 WHERE EXISTS
		(SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner')
		ON CONFLICT (workspace_id, client_token) WHERE client_token <> '' DO NOTHING
		RETURNING id`, workspaceID, userID, title, string(payload), token).Scan(&planID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Either this key already made a plan, or the user is not an owner.
		tx.Rollback(ctx)
		err = r.DB.QueryRow(ctx, `SELECT id FROM startup_plans WHERE workspace_id = $1 AND client_token = $2
			AND EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $3 AND role = 'owner')`,
			workspaceID, token, userID).Scan(&planID)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, ErrNotFound
		}
		return planID, false, err
	}
	if err != nil {
		return 0, false, err
	}
	for i, t := range tasks {
		priority := "medium"
		if i == 0 {
			priority = "high" // the recommended first action
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tasks (workspace_id, title, notes, priority, created_by) VALUES ($1, $2, $3, $4, $5)`,
			workspaceID, t.Title, t.Notes, priority, userID); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return planID, true, nil
}
