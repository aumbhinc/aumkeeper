package repository

import (
	"context"
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
)

func (r *taskRepository) IssuesFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskIssue, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT i.id, i.task_id, i.title, i.resolved
		FROM task_issues i JOIN tasks t ON t.id = i.task_id
		WHERE t.workspace_id = $1 AND t.id = ANY($2::bigint[])
		ORDER BY i.task_id, i.id
	`, workspaceID, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("list task issues: %w", err)
	}
	defer rows.Close()
	issues := make(map[int][]domain.TaskIssue)
	for rows.Next() {
		var issue domain.TaskIssue
		if err := rows.Scan(&issue.ID, &issue.TaskID, &issue.Title, &issue.Resolved); err != nil {
			return nil, fmt.Errorf("scan task issue: %w", err)
		}
		issues[issue.TaskID] = append(issues[issue.TaskID], issue)
	}
	return issues, rows.Err()
}

// Lock the parent so an issue change and a task completion or cancellation
// cannot both treat the same task as open after it has been closed.
func (r *taskRepository) AddIssue(ctx context.Context, workspaceID, taskID int, title string) error {
	tag, err := r.repos.DB.Exec(ctx, `
		INSERT INTO task_issues (task_id, title)
		SELECT id, $3 FROM tasks
		WHERE workspace_id = $1 AND id = $2 AND status IN ('todo', 'in_progress')
		FOR UPDATE
	`, workspaceID, taskID, title)
	if err != nil {
		return fmt.Errorf("add task issue: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.missingOrClosed(ctx, workspaceID, taskID)
	}
	return nil
}

func (r *taskRepository) SetIssueResolved(ctx context.Context, workspaceID, taskID, issueID int, resolved bool) error {
	return r.changeOpenIssue(ctx, `UPDATE task_issues i SET resolved = $4`, workspaceID, taskID, issueID, resolved)
}

func (r *taskRepository) DeleteIssue(ctx context.Context, workspaceID, taskID, issueID int) error {
	return r.changeOpenIssue(ctx, `DELETE FROM task_issues i`, workspaceID, taskID, issueID)
}

// changeOpenIssue runs change (an UPDATE ... SET or DELETE FROM on
// task_issues aliased i) on one issue, only while its task is open in this
// workspace. The parent row is locked, as in AddIssue.
func (r *taskRepository) changeOpenIssue(ctx context.Context, change string, workspaceID, taskID, issueID int, extra ...any) error {
	using := "FROM"
	if strings.HasPrefix(change, "DELETE") {
		using = "USING"
	}
	var status string
	var changed bool
	args := append([]any{workspaceID, taskID, issueID}, extra...)
	err := r.repos.DB.QueryRow(ctx, `
		WITH parent AS (
			SELECT id, status FROM tasks
			WHERE workspace_id = $1 AND id = $2
			FOR UPDATE
		), changed AS (
			`+change+`
			`+using+` parent t
			WHERE i.task_id = t.id AND i.id = $3 AND t.status IN ('todo', 'in_progress')
			RETURNING i.id
		)
		SELECT COALESCE((SELECT status FROM parent), ''), EXISTS (SELECT 1 FROM changed)
	`, args...).Scan(&status, &changed)
	if err != nil {
		return fmt.Errorf("change task issue: %w", err)
	}
	if changed {
		return nil
	}
	switch status {
	case domain.TaskDone, domain.TaskSubmitted, domain.TaskCancelled:
		return ErrTaskClosed
	default:
		return ErrNotFound
	}
}
