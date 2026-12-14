package repository

import (
	"context"
	"errors"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var ErrPickupAddressRequired = errors.New("add a public pickup address first")

// Storefront contains merchant-approved public identity only.
type Storefront struct {
	WorkspaceID                                     int
	Slug, DisplayName, Description, ContactEmail    string
	PickupAddress, PublicPhone, ArrivalInstructions string
	Enabled, LegacyPickup, HasLogo, HasBanner       bool
}

func (s Storefront) PickupLocationReady() bool {
	return s.PickupAddress != "" || s.LegacyPickup
}

func (s Storefront) PickupDetails() domain.PickupDetails {
	return domain.PickupDetails{
		StoreName: s.DisplayName, Address: s.PickupAddress, Phone: s.PublicPhone,
		ContactEmail: s.ContactEmail, Instructions: s.ArrivalInstructions,
	}
}

type StorefrontQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

const storefrontProjection = `
	SELECT s.workspace_id, s.slug, s.display_name, s.description, s.contact_email, s.enabled,
		s.pickup_address, s.public_phone, s.arrival_instructions, s.legacy_pickup,
		EXISTS (SELECT 1 FROM storefront_brand_images i WHERE i.workspace_id = s.workspace_id AND i.kind = 'logo'),
		EXISTS (SELECT 1 FROM storefront_brand_images i WHERE i.workspace_id = s.workspace_id AND i.kind = 'banner')
	FROM storefronts s
`

func scanStorefront(row pgx.Row) (Storefront, error) {
	var s Storefront
	err := row.Scan(&s.WorkspaceID, &s.Slug, &s.DisplayName, &s.Description, &s.ContactEmail, &s.Enabled,
		&s.PickupAddress, &s.PublicPhone, &s.ArrivalInstructions, &s.LegacyPickup, &s.HasLogo, &s.HasBanner)
	return s, err
}

// PublicStorefront resolves an explicitly enabled storefront. Unknown and
// disabled storefronts both return pgx.ErrNoRows. Never resolve by user input
// supplied as a workspace ID.
func PublicStorefront(ctx context.Context, db StorefrontQueryer, slug string) (Storefront, error) {
	return scanStorefront(db.QueryRow(ctx, storefrontProjection+` WHERE s.slug = $1 AND s.enabled`, slug))
}

// TrackingStorefront finds a store for a guest's existing order, even after
// the merchant has turned the storefront off. Turning a store off stops new
// orders; it must not strand customers who already ordered. Use it only for
// order status and link recovery, never to browse or sell.
func TrackingStorefront(ctx context.Context, db StorefrontQueryer, slug string) (Storefront, error) {
	return scanStorefront(db.QueryRow(ctx, storefrontProjection+` WHERE s.slug = $1`, slug))
}
