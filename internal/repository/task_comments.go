package repository

import (
	"context"
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
)

func (r *taskRepository) CommentsFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskComment, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT c.id, c.task_id, c.author, c.body, c.created_at
		FROM task_comments c JOIN tasks t ON t.id = c.task_id
		WHERE t.workspace_id = $1 AND t.id = ANY($2::bigint[])
		ORDER BY c.task_id, c.id
	`, workspaceID, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("list task comments: %w", err)
	}
	defer rows.Close()
	out := make(map[int][]domain.TaskComment)
	for rows.Next() {
		var c domain.TaskComment
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Author, &c.Body, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan task comment: %w", err)
		}
		out[c.TaskID] = append(out[c.TaskID], c)
	}
	return out, rows.Err()
}

func (r *taskRepository) AddComment(ctx context.Context, workspaceID, taskID, userID int, author, body string) error {
	tag, err := r.repos.DB.Exec(ctx, `
		INSERT INTO task_comments (task_id, user_id, author, body)
		SELECT id, $3, $4, $5 FROM tasks WHERE workspace_id = $1 AND id = $2
	`, workspaceID, taskID, nullIfZero(userID), author, body)
	if err != nil {
		return fmt.Errorf("add task comment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *taskRepository) AssignMany(ctx context.Context, workspaceID int, ids []int, staffID int) (int, error) {
	var staffOK bool
	var changed int
	err := r.repos.DB.QueryRow(ctx, `
		WITH ok AS (
			SELECT ($3::bigint IS NULL OR EXISTS (
				SELECT 1 FROM staff WHERE id = $3 AND workspace_id = $1)) AS staff_ok
		), upd AS (
			UPDATE tasks SET staff_id = $3, updated_at = NOW()
			WHERE workspace_id = $1 AND id = ANY($2::bigint[]) AND status IN ('todo', 'in_progress')
			  AND (SELECT staff_ok FROM ok)
			RETURNING id
		)
		SELECT (SELECT staff_ok FROM ok), (SELECT count(*) FROM upd)
	`, workspaceID, ids, nullIfZero(staffID)).Scan(&staffOK, &changed)
	if err != nil {
		return 0, fmt.Errorf("reassign tasks: %w", err)
	}
	if !staffOK {
		return 0, ErrStaffNotInWorkspace
	}
	return changed, nil
}

// likePattern turns a search into an ILIKE pattern that matches it
// anywhere, with % and _ taken literally.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}
