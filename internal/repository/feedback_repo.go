package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/domain"
)

// FeedbackRepository stores in-app feedback. Lists span every workspace:
// they are for AumKeeper's own team.
type FeedbackRepository interface {
	Create(ctx context.Context, f domain.Feedback) (domain.Feedback, error)
	// List returns feedback newest first; status "" means any.
	List(ctx context.Context, status string, limit int) ([]domain.Feedback, error)
	// Counts returns how many items have each status.
	Counts(ctx context.Context) (map[string]int, error)
	// Update sets status, issue link and note; ErrNotFound if missing.
	Update(ctx context.Context, id int, status, issueURL, note string) error
}

type feedbackRepository struct{ repos *Repositories }

func NewFeedbackRepository(r *Repositories) FeedbackRepository { return &feedbackRepository{repos: r} }

func (r *feedbackRepository) Create(ctx context.Context, f domain.Feedback) (domain.Feedback, error) {
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO feedback (workspace_id, workspace_name, user_id, user_email, kind, message, page, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, status, created_at, updated_at`,
		nullIfZero(f.WorkspaceID), f.WorkspaceName, nullIfZero(f.UserID), f.UserEmail,
		f.Kind, f.Message, f.Page, f.UserAgent,
	).Scan(&f.ID, &f.Status, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		return domain.Feedback{}, fmt.Errorf("create feedback: %w", err)
	}
	return f, nil
}

func (r *feedbackRepository) List(ctx context.Context, status string, limit int) ([]domain.Feedback, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, COALESCE(workspace_id, 0), workspace_name, COALESCE(user_id, 0), user_email,
		       kind, message, page, user_agent, status, issue_url, team_note, created_at, updated_at
		FROM feedback
		WHERE $1 = '' OR status = $1
		ORDER BY created_at DESC, id DESC
		LIMIT $2`, status, limit)
	if err != nil {
		return nil, fmt.Errorf("list feedback: %w", err)
	}
	defer rows.Close()
	var out []domain.Feedback
	for rows.Next() {
		var f domain.Feedback
		if err := rows.Scan(&f.ID, &f.WorkspaceID, &f.WorkspaceName, &f.UserID, &f.UserEmail,
			&f.Kind, &f.Message, &f.Page, &f.UserAgent, &f.Status, &f.IssueURL, &f.TeamNote,
			&f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan feedback: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (r *feedbackRepository) Counts(ctx context.Context) (map[string]int, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT status, count(*) FROM feedback GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("count feedback: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, fmt.Errorf("scan feedback counts: %w", err)
		}
		out[s] = n
	}
	return out, rows.Err()
}

func (r *feedbackRepository) Update(ctx context.Context, id int, status, issueURL, note string) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE feedback SET status = $2, issue_url = $3, team_note = $4, updated_at = NOW()
		WHERE id = $1`, id, status, issueURL, note)
	if err != nil {
		return fmt.Errorf("update feedback: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
