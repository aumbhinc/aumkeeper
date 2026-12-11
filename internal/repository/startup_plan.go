package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
