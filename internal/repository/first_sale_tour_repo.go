package repository

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TourDB is what the first-sale tour needs from the database.
type TourDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// FirstSaleTour is where one person stands in the first-sale tour (#1177).
// Product and sale come from the business's records created since the tour
// (re)started; ReportSeen and Skipped are the person's own choices.
type FirstSaleTour struct {
	Started     bool // a row exists: the person has acted on the tour
	Skipped     bool
	HasProduct  bool
	HasSale     bool
	ReportSeen  bool
	NewBusiness bool // the business was set up in the last 30 days
}

// FirstSaleTourRepository keeps tour choices per workspace and user. Every
// statement is scoped by workspace_id; callers take both ids from the
// signed-in session, never from the request.
type FirstSaleTourRepository struct{ db TourDB }

func NewFirstSaleTourRepository(db TourDB) *FirstSaleTourRepository {
	return &FirstSaleTourRepository{db: db}
}

// Get reads the tour state for one user in one workspace.
func (r *FirstSaleTourRepository) Get(ctx context.Context, workspaceID, userID int) (FirstSaleTour, error) {
	var t FirstSaleTour
	err := r.db.QueryRow(ctx, `
		WITH s AS (
			SELECT started_at, skipped_at, report_seen_at
			FROM first_sale_tour WHERE workspace_id = $1 AND user_id = $2
		)
		SELECT
			EXISTS (SELECT 1 FROM s),
			COALESCE((SELECT skipped_at IS NOT NULL FROM s), false),
			EXISTS (SELECT 1 FROM products p WHERE p.workspace_id = $1
			        AND p.created_at >= COALESCE((SELECT started_at FROM s), 'epoch')),
			EXISTS (SELECT 1 FROM orders o WHERE o.workspace_id = $1
			        AND o.created_at >= COALESCE((SELECT started_at FROM s), 'epoch')),
			COALESCE((SELECT report_seen_at IS NOT NULL FROM s), false),
			COALESCE((SELECT created_at > NOW() - interval '30 days' FROM workspaces WHERE id = $1), false)
	`, workspaceID, userID).Scan(&t.Started, &t.Skipped, &t.HasProduct, &t.HasSale, &t.ReportSeen, &t.NewBusiness)
	if err != nil {
		return FirstSaleTour{}, fmt.Errorf("first sale tour: %w", err)
	}
	return t, nil
}

// Begin remembers that the tour has been shown to this person, so it keeps
// its place even before they skip or finish anything. It never changes an
// existing row.
func (r *FirstSaleTourRepository) Begin(ctx context.Context, workspaceID, userID int) error {
	return r.exec(ctx, "begin", `
		INSERT INTO first_sale_tour (workspace_id, user_id) VALUES ($1, $2)
		ON CONFLICT (workspace_id, user_id) DO NOTHING`, workspaceID, userID)
}

// Skip hides the tour; progress is kept.
func (r *FirstSaleTourRepository) Skip(ctx context.Context, workspaceID, userID int) error {
	return r.exec(ctx, "skip", `
		INSERT INTO first_sale_tour (workspace_id, user_id, skipped_at) VALUES ($1, $2, NOW())
		ON CONFLICT (workspace_id, user_id) DO UPDATE SET skipped_at = NOW()`, workspaceID, userID)
}

// Resume brings a skipped tour back where it was.
func (r *FirstSaleTourRepository) Resume(ctx context.Context, workspaceID, userID int) error {
	return r.exec(ctx, "resume", `
		UPDATE first_sale_tour SET skipped_at = NULL
		WHERE workspace_id = $1 AND user_id = $2`, workspaceID, userID)
}

// Replay starts again from step 1: only what is created from now counts.
func (r *FirstSaleTourRepository) Replay(ctx context.Context, workspaceID, userID int) error {
	return r.exec(ctx, "replay", `
		INSERT INTO first_sale_tour (workspace_id, user_id, started_at) VALUES ($1, $2, NOW())
		ON CONFLICT (workspace_id, user_id) DO UPDATE
		SET started_at = NOW(), skipped_at = NULL, report_seen_at = NULL`, workspaceID, userID)
}

// MarkReportSeen records that the person opened their sales after the sale.
func (r *FirstSaleTourRepository) MarkReportSeen(ctx context.Context, workspaceID, userID int) error {
	return r.exec(ctx, "report", `
		INSERT INTO first_sale_tour (workspace_id, user_id, report_seen_at) VALUES ($1, $2, NOW())
		ON CONFLICT (workspace_id, user_id) DO UPDATE SET report_seen_at = NOW()`, workspaceID, userID)
}

func (r *FirstSaleTourRepository) exec(ctx context.Context, what, sql string, args ...any) error {
	if _, err := r.db.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("first sale tour %s: %w", what, err)
	}
	return nil
}
