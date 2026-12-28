package repository

import (
	"aumkeeper/internal/domain"
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type TaskProjects interface {
	Milestones(context.Context, int) ([]domain.TaskMilestone, error)
	// AddMilestone saves a milestone with its NewTasks, and a new project
	// when ProjectID is 0. All of it is saved, or none. It returns the
	// milestone's ID.
	AddMilestone(context.Context, int, domain.TaskMilestone) (int, error)
	// AddTasks adds one task per title under a milestone.
	AddTasks(ctx context.Context, ws, milestone, createdBy int, titles []string) error
	MoveTasks(context.Context, int, []int, int) error
	// EditProject renames a project and changes its target, which cannot
	// fall before one of its milestones.
	EditProject(ctx context.Context, ws, id int, title, target string) error
	// EditMilestone saves m's title, due date and project. Its tasks stay
	// with it when it moves to another project.
	EditMilestone(context.Context, int, domain.TaskMilestone) error
}

// Milestones lists every project's milestones, grouped by project. A project
// left without milestones is one row whose ID is 0. TaskIDs include cancelled
// tasks; Done and Total do not.
func (r *taskRepository) Milestones(ctx context.Context, ws int) ([]domain.TaskMilestone, error) {
	rows, err := r.repos.DB.Query(ctx, `
 SELECT p.id,p.title,p.target::text,COALESCE(m.id,0),COALESCE(m.title,''),COALESCE(m.due::text,''),
 count(t.id) FILTER (WHERE t.status='done'),count(t.id) FILTER (WHERE t.status <> 'cancelled'),
 array_agg(t.id) FILTER (WHERE t.id IS NOT NULL)
 FROM task_projects p LEFT JOIN task_milestones m ON m.workspace_id=p.workspace_id AND m.project_id=p.id
 LEFT JOIN tasks t ON t.workspace_id=m.workspace_id AND t.milestone_id=m.id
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
func (r *taskRepository) AddMilestone(ctx context.Context, ws int, m domain.TaskMilestone) (int, error) {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if m.ProjectID == 0 {
		err = tx.QueryRow(ctx, `INSERT INTO task_projects(workspace_id,title,target) VALUES($1,$2,$3::text::date) RETURNING id`, ws, m.Project, m.Target).Scan(&m.ProjectID)
		if err != nil {
			return 0, err
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO task_milestones(workspace_id,project_id,title,due)
 SELECT workspace_id,id,$3,$4::text::date FROM task_projects WHERE workspace_id=$1 AND id=$2 AND target >= $4::text::date RETURNING id`, ws, m.ProjectID, m.Title, m.Due).Scan(&m.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if err := addTasks(ctx, tx, ws, m.ID, m.CreatedBy, m.NewTasks); err != nil {
		return 0, err
	}
	return m.ID, tx.Commit(ctx)
}

func (r *taskRepository) AddTasks(ctx context.Context, ws, milestone, createdBy int, titles []string) error {
	return pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		return addTasks(ctx, tx, ws, milestone, createdBy, titles)
	})
}

// addTasks inserts one at a time so the IDs, and so the list, keep the
// order they were typed in.
func addTasks(ctx context.Context, tx pgx.Tx, ws, milestone, createdBy int, titles []string) error {
	for _, title := range titles {
		tag, err := tx.Exec(ctx, `INSERT INTO tasks(workspace_id,title,notes,priority,status,created_by,milestone_id)
 SELECT workspace_id,$3,'','medium','todo',$4,id FROM task_milestones WHERE workspace_id=$1 AND id=$2`, ws, milestone, title, nullIfZero(createdBy))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotFound
		}
	}
	return nil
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

func (r *taskRepository) EditProject(ctx context.Context, ws, id int, title, target string) error {
	tag, err := r.repos.DB.Exec(ctx, `UPDATE task_projects p SET title=$3, target=$4::text::date
 WHERE p.workspace_id=$1 AND p.id=$2 AND NOT EXISTS (
 SELECT 1 FROM task_milestones m WHERE m.workspace_id=$1 AND m.project_id=$2 AND m.due > $4::text::date)`, ws, id, title, target)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *taskRepository) EditMilestone(ctx context.Context, ws int, m domain.TaskMilestone) error {
	tag, err := r.repos.DB.Exec(ctx, `UPDATE task_milestones m SET title=$4, due=$5::text::date, project_id=p.id
 FROM task_projects p
 WHERE m.workspace_id=$1 AND m.id=$2 AND p.workspace_id=$1 AND p.id=$3 AND p.target >= $5::text::date`, ws, m.ID, m.ProjectID, m.Title, m.Due)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}
