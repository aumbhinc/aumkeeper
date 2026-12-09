package repository

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Storefront contains merchant-approved public identity only.
type Storefront struct {
	WorkspaceID  int
	Slug         string
	DisplayName  string
	Description  string
	ContactEmail string
	Enabled      bool
}

type StorefrontQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// PublicStorefront resolves an explicitly enabled storefront. Unknown and
// disabled storefronts both return pgx.ErrNoRows. Never resolve by user input
// supplied as a workspace ID.
func PublicStorefront(ctx context.Context, db StorefrontQueryer, slug string) (Storefront, error) {
	var s Storefront
	err := db.QueryRow(ctx, `
		SELECT workspace_id, slug, display_name, description, contact_email, enabled
		FROM storefronts WHERE slug = $1 AND enabled = TRUE
	`, slug).Scan(&s.WorkspaceID, &s.Slug, &s.DisplayName, &s.Description, &s.ContactEmail, &s.Enabled)
	return s, err
}
