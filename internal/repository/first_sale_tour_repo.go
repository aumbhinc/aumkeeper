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
// Product and sale come from the business's own records: an active product
// (a draft from the onboarding photo is not for sale yet, #1328), and only a
// completed (fulfilled) sale, since an open or cancelled order is not a
// sale. ReportSeen and Skipped are the person's own choices.
type FirstSaleTour struct {
	Started    bool // a row exists: the person has acted on the tour
	Skipped    bool
	HasProduct bool
	// StockProduct is an active product to stock first when none has any
	// stock yet: the counter refuses an out-of-stock product, and the
	// product from the onboarding photo starts with none (#1328). 0 when
	// some product is in stock or there is none.
	StockProduct int
	// DraftProduct is the newest draft when no product is active: it is
	// waiting on the Go online review (#1329). 0 otherwise. A draft with an
	// age limit is left out: it is sold in the store only, so that review
	// can never put it online.
	DraftProduct int
	HasSale      bool
	HasOrder     bool // any order that isn't cancelled: the business already rings up sales
	ReportSeen   bool
	NewBusiness  bool // the business was set up in the last 30 days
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
			SELECT skipped_at, report_seen_at
			FROM first_sale_tour WHERE workspace_id = $1 AND user_id = $2
		)
		SELECT
			EXISTS (SELECT 1 FROM s),
			COALESCE((SELECT skipped_at IS NOT NULL FROM s), false),
			EXISTS (SELECT 1 FROM products p WHERE p.workspace_id = $1 AND p.status = 'active'),
			COALESCE((SELECT p.id FROM products p
			  WHERE p.workspace_id = $1 AND p.status = 'active' AND p.track_stock
			    AND NOT EXISTS (SELECT 1 FROM products q
			      WHERE q.workspace_id = $1 AND q.status = 'active'
			        AND CASE WHEN q.track_stock THEN q.stock_quantity > 0 ELSE NOT q.sold_out END)
			  ORDER BY p.id LIMIT 1), 0),
			COALESCE((SELECT p.id FROM products p
			  WHERE p.workspace_id = $1 AND p.status = 'draft' AND p.min_age IS NULL
			    AND NOT EXISTS (SELECT 1 FROM products q
			      WHERE q.workspace_id = $1 AND q.status = 'active')
			  ORDER BY p.id DESC LIMIT 1), 0),
			EXISTS (SELECT 1 FROM orders o WHERE o.workspace_id = $1 AND o.status = 'fulfilled'),
			EXISTS (SELECT 1 FROM orders o WHERE o.workspace_id = $1 AND o.status <> 'cancelled'),
			COALESCE((SELECT report_seen_at IS NOT NULL FROM s), false),
			COALESCE((SELECT created_at > NOW() - interval '30 days' FROM workspaces WHERE id = $1), false)
	`, workspaceID, userID).Scan(&t.Started, &t.Skipped, &t.HasProduct, &t.StockProduct, &t.DraftProduct, &t.HasSale, &t.HasOrder, &t.ReportSeen, &t.NewBusiness)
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
