package repository

import (
	"aumkeeper/internal/domain"
	"context"
	"github.com/jackc/pgx/v5"
)

type TaskProjects interface {
	Milestones(context.Context, int) ([]domain.TaskMilestone, error)
	AddMilestone(context.Context, int, domain.TaskMilestone) error
	MoveTasks(context.Context, int, []int, int) error
}

func (r *taskRepository) Milestones(ctx context.Context, ws int) ([]domain.TaskMilestone, error) {
	rows, err := r.repos.DB.Query(ctx, `
 SELECT p.id,p.title,p.target::text,m.id,m.title,m.due::text,
 count(t.id) FILTER (WHERE t.status='done'),count(t.id),
 array_agg(t.id) FILTER (WHERE t.id IS NOT NULL)
 FROM task_projects p JOIN task_milestones m ON m.workspace_id=p.workspace_id AND m.project_id=p.id
 LEFT JOIN tasks t ON t.workspace_id=m.workspace_id AND t.milestone_id=m.id AND t.status <> 'cancelled'
 WHERE p.workspace_id=$1 GROUP BY p.id,m.id ORDER BY p.target,p.id,m.due,m.id`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.TaskMilestone
	for rows.Next() {
		var m domain.TaskMilestone
		if err := rows.Scan(&m.ProjectID, &m.Project, &m.Target, &m.ID, &m.Title, &m.Due, &m.Done, &m.Total, &m.TaskIDs); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Create the first milestone and its project together.
func (r *taskRepository) AddMilestone(ctx context.Context, ws int, m domain.TaskMilestone) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if m.ProjectID == 0 {
		err = tx.QueryRow(ctx, `INSERT INTO task_projects(workspace_id,title,target) VALUES($1,$2,$3::text::date) RETURNING id`, ws, m.Project, m.Target).Scan(&m.ProjectID)
		if err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO task_milestones(workspace_id,project_id,title,due)
 SELECT workspace_id,id,$3,$4::text::date FROM task_projects WHERE workspace_id=$1 AND id=$2 AND target >= $4::text::date`, ws, m.ProjectID, m.Title, m.Due)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func (r *taskRepository) MoveTasks(ctx context.Context, ws int, ids []int, dest int) error {
	return pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE tasks SET milestone_id=NULLIF($3::bigint,0), updated_at=now()
 WHERE workspace_id=$1 AND id=ANY($2::bigint[]) AND status <> 'cancelled'
 AND ($3=0 OR EXISTS(SELECT 1 FROM task_milestones WHERE workspace_id=$1 AND id=$3))`, ws, ids, dest)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(ids)) {
			return ErrNotFound
		}
		return nil
	})
}
