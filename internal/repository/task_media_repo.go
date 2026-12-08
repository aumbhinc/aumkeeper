package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// TaskMediaRepository stores photos, videos and links on tasks. Lists
// never load the files themselves.
type TaskMediaRepository interface {
	// AddMedia attaches m (with data for photos and videos) to its task;
	// ErrNotFound if the task isn't in the workspace.
	AddMedia(ctx context.Context, m domain.TaskMedia, data []byte) (domain.TaskMedia, error)
	// MediaFor returns the media of these tasks by task ID, oldest first.
	MediaFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskMedia, error)
	// CountMedia is how many items a task has.
	CountMedia(ctx context.Context, workspaceID, taskID int) (int, error)
	// MediaFile returns one item and its file; ErrNotFound if missing.
	MediaFile(ctx context.Context, workspaceID, taskID, id int) (domain.TaskMedia, []byte, error)
	// DeleteMedia removes one item; ErrNotFound if missing.
	DeleteMedia(ctx context.Context, workspaceID, taskID, id int) error
}

type taskMediaRepository struct{ repos *Repositories }

func NewTaskMediaRepository(r *Repositories) TaskMediaRepository {
	return &taskMediaRepository{repos: r}
}

const taskMediaColumns = `m.id, m.workspace_id, m.task_id, m.kind, m.title, m.url, m.content_type, m.size,
	COALESCE(m.created_by, 0), m.created_at`

func scanTaskMedia(row interface{ Scan(...any) error }, extra ...any) (domain.TaskMedia, error) {
	var m domain.TaskMedia
	err := row.Scan(append([]any{&m.ID, &m.WorkspaceID, &m.TaskID, &m.Kind, &m.Title, &m.URL,
		&m.ContentType, &m.Size, &m.CreatedBy, &m.CreatedAt}, extra...)...)
	return m, err
}

func (r *taskMediaRepository) AddMedia(ctx context.Context, m domain.TaskMedia, data []byte) (domain.TaskMedia, error) {
	var file any
	if data != nil {
		file = data
	}
	out, err := scanTaskMedia(r.repos.DB.QueryRow(ctx, `
		INSERT INTO task_media AS m (workspace_id, task_id, kind, title, url, content_type, data, size, created_by)
		SELECT t.workspace_id, t.id, $3, $4, $5, $6, $7, $8, $9
		FROM tasks t WHERE t.workspace_id = $1 AND t.id = $2
		RETURNING `+taskMediaColumns,
		m.WorkspaceID, m.TaskID, m.Kind, m.Title, m.URL, m.ContentType, file, len(data), nullIfZero(m.CreatedBy)))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskMedia{}, ErrNotFound
	}
	if err != nil {
		return domain.TaskMedia{}, fmt.Errorf("add task media: %w", err)
	}
	return out, nil
}

func (r *taskMediaRepository) MediaFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskMedia, error) {
	out := map[int][]domain.TaskMedia{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+taskMediaColumns+`
		FROM task_media m
		WHERE m.workspace_id = $1 AND m.task_id = ANY($2::bigint[])
		ORDER BY m.task_id, m.id
	`, workspaceID, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("list task media: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		m, err := scanTaskMedia(rows)
		if err != nil {
			return nil, fmt.Errorf("scan task media: %w", err)
		}
		out[m.TaskID] = append(out[m.TaskID], m)
	}
	return out, rows.Err()
}

func (r *taskMediaRepository) CountMedia(ctx context.Context, workspaceID, taskID int) (int, error) {
	var n int
	err := r.repos.DB.QueryRow(ctx,
		`SELECT count(*) FROM task_media WHERE workspace_id = $1 AND task_id = $2`, workspaceID, taskID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count task media: %w", err)
	}
	return n, nil
}

func (r *taskMediaRepository) MediaFile(ctx context.Context, workspaceID, taskID, id int) (domain.TaskMedia, []byte, error) {
	var data []byte
	m, err := scanTaskMedia(r.repos.DB.QueryRow(ctx, `
		SELECT `+taskMediaColumns+`, m.data
		FROM task_media m
		WHERE m.workspace_id = $1 AND m.task_id = $2 AND m.id = $3
	`, workspaceID, taskID, id), &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskMedia{}, nil, ErrNotFound
	}
	if err != nil {
		return domain.TaskMedia{}, nil, fmt.Errorf("get task media: %w", err)
	}
	return m, data, nil
}

func (r *taskMediaRepository) DeleteMedia(ctx context.Context, workspaceID, taskID, id int) error {
	tag, err := r.repos.DB.Exec(ctx,
		`DELETE FROM task_media WHERE workspace_id = $1 AND task_id = $2 AND id = $3`, workspaceID, taskID, id)
	if err != nil {
		return fmt.Errorf("delete task media: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
