package repository

import (
	"context"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DesignCopy is what AumKeeper staff may prepare in a store's Studio draft
// (#1403): the colour, text size, headline, button and search text. The
// rest of the draft (menu, sections, categories, promotion, picture) is
// kept as the owner left it.
type DesignCopy struct {
	Accent, Type              string
	Headline, Subline         string
	ButtonLabel, ButtonTarget string
	SEOTitle, SEODescription  string
}

// SupportStudioDraft loads ws's Studio draft for staff. It needs an
// unclaimed workspace or an active grant that includes 'design'; otherwise
// ErrNotProspect. A workspace without a storefront is pgx.ErrNoRows.
func SupportStudioDraft(ctx context.Context, pool *pgxpool.Pool, ws int) (StudioDraft, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return StudioDraft{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := lockEditable(ctx, tx, ws, "design"); err != nil {
		return StudioDraft{}, err
	}
	return LoadStudioDraft(ctx, tx, ws)
}

// SaveSupportStudioDraft saves c into ws's Studio draft. Customers see no
// change: only the business's owner or an administrator publishes, from Store
// Studio, and that publish
// names the revision they reviewed. baseRevision is the revision staff
// loaded, so an owner's newer draft is never overwritten.
func SaveSupportStudioDraft(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, c DesignCopy, baseRevision int) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The store first, then the business, as publishing does; the other way
	// round the two could wait for each other.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM storefronts WHERE workspace_id=$1 FOR UPDATE`, ws); err != nil {
		return err
	}
	delegated, err := lockEditable(ctx, tx, ws, "design")
	if err != nil {
		return err
	}
	d, err := LoadStudioDraft(ctx, tx, ws)
	if err != nil {
		return err
	}
	if d.Revision != baseRevision {
		return ErrStudioDraftConflict
	}
	t := d.Theme
	t.Accent, t.Type = c.Accent, c.Type
	t.Hero.Headline, t.Hero.Subline = c.Headline, c.Subline
	t.Hero.ButtonLabel, t.Hero.ButtonTarget = c.ButtonLabel, c.ButtonTarget
	t.SEO = domain.StoreSEO{Title: c.SEOTitle, Description: c.SEODescription}
	// updated_by stays empty: staff are not members of this business. The
	// audit entry below names them.
	saved, err := SaveStudioDraft(ctx, tx, ws, domain.User{}, t, baseRevision)
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, ws, admin, "edit_design_draft", map[string]any{"revision": saved.Revision, "delegated": delegated}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
