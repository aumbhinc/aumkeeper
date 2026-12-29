package repository

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/currency"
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
	// PickupPaused, PrepMinutes and CutoffMinutes feed the pickup
	// availability rule (#523); TimeZone is the business's ("" = default).
	PickupPaused               bool
	PrepMinutes, CutoffMinutes int
	TimeZone                   string
	// Currency is the business's ISO 4217 code; every price in the store is
	// in it.
	Currency string
	// Tax is what the business calls its tax (#1339). Its registration
	// number is on invoices, not on the public store, so it stays out.
	Tax currency.Tax
	// Restaurant is set when the business picked restaurant at setup
	// (services.IndustryRestaurant, spelled out in the projection), so the
	// store says "Menu" (#1304).
	Restaurant bool
	// Theme is the published look (#921). Drafts live in
	// storefront_studio_drafts and are never read here (#922).
	Theme domain.StoreTheme
	// AgeGate is the age visitors confirm before seeing the store (18 or
	// 21), 0 for none (#1166). A self-declaration, not an ID check.
	AgeGate int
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
		EXISTS (SELECT 1 FROM storefront_brand_images i WHERE i.workspace_id = s.workspace_id AND i.kind = 'banner'),
		s.pickup_paused, s.pickup_prep_minutes, s.pickup_cutoff_minutes,
		COALESCE((SELECT w.time_zone FROM workspaces w WHERE w.id = s.workspace_id), ''),
		COALESCE((SELECT w.industry = 'Restaurant & food service' FROM workspaces w WHERE w.id = s.workspace_id), false),
		s.theme, COALESCE(s.age_gate, 0),
		(SELECT w.currency FROM workspaces w WHERE w.id = s.workspace_id),
		COALESCE((SELECT w.country FROM workspaces w WHERE w.id = s.workspace_id), ''),
		COALESCE((SELECT w.tax_name FROM workspaces w WHERE w.id = s.workspace_id), '')
	FROM storefronts s
`

func scanStorefront(row pgx.Row) (Storefront, error) {
	var s Storefront
	var theme []byte
	var country, taxName string
	err := row.Scan(&s.WorkspaceID, &s.Slug, &s.DisplayName, &s.Description, &s.ContactEmail, &s.Enabled,
		&s.PickupAddress, &s.PublicPhone, &s.ArrivalInstructions, &s.LegacyPickup, &s.HasLogo, &s.HasBanner,
		&s.PickupPaused, &s.PrepMinutes, &s.CutoffMinutes, &s.TimeZone, &s.Restaurant, &theme, &s.AgeGate, &s.Currency, &country, &taxName)
	if err != nil {
		return s, err
	}
	s.Tax = currency.TaxFor(country, taxName, "")
	// Every theme is validated before it is stored. One that no longer
	// validates (an approved choice was retired) falls back to the default
	// look rather than taking the store down.
	if t, terr := domain.DecodeStoreTheme(theme); terr == nil {
		s.Theme = t
	}
	return s, nil
}

// PublicStorefront resolves an explicitly enabled storefront. Unknown and
// disabled storefronts both return pgx.ErrNoRows. Never resolve by user input
// supplied as a workspace ID.
func PublicStorefront(ctx context.Context, db StorefrontQueryer, slug string) (Storefront, error) {
	return scanStorefront(db.QueryRow(ctx, storefrontProjection+` WHERE s.slug = $1 AND s.enabled`, slug))
}

// StoreContact is the address and phone a business saved for its online
// store, for its own printed pages. Both are "" when it has no store yet.
func StoreContact(ctx context.Context, db StorefrontQueryer, workspaceID int) (address, phone string, err error) {
	err = db.QueryRow(ctx, `SELECT pickup_address, public_phone FROM storefronts WHERE workspace_id = $1`, workspaceID).Scan(&address, &phone)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return address, phone, err
}

// TrackingStorefront finds a store for a guest's existing order, even after
// the merchant has turned the storefront off. Turning a store off stops new
// orders; it must not strand customers who already ordered. Use it only for
// order status and link recovery, never to browse or sell.
func TrackingStorefront(ctx context.Context, db StorefrontQueryer, slug string) (Storefront, error) {
	return scanStorefront(db.QueryRow(ctx, storefrontProjection+` WHERE s.slug = $1`, slug))
}

// LiveStore is a published store: its address and last change (#1198).
type LiveStore struct {
	Slug    string
	Updated time.Time
}

// LiveStores lists published (enabled) stores, newest change first, at most
// limit: address and last change only. It serves the staff-only
// /admin/stores/live.json (#1198); the stores are not listed publicly.
func LiveStores(ctx context.Context, db StorefrontLister, limit int) ([]LiveStore, error) {
	rows, err := db.Query(ctx, `SELECT slug, updated_at FROM storefronts WHERE enabled ORDER BY updated_at DESC, slug LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LiveStore, 0)
	for rows.Next() {
		var s LiveStore
		if err := rows.Scan(&s.Slug, &s.Updated); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// StorefrontLister is the query side LiveStores needs.
type StorefrontLister interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// SetStorefrontAgeGate sets the age visitors confirm before seeing the
// store (MinAgeLowest..MinAgeHighest), or clears it with 0 (#1166). It
// requires prior owner authorization and is scoped to the workspace.
func SetStorefrontAgeGate(ctx context.Context, db CommerceDB, workspaceID, age int) error {
	if workspaceID <= 0 {
		return ErrNotFound
	}
	var v any
	if age != 0 {
		if !ValidMinAge(age) {
			return ErrInvalidMinAge
		}
		v = int16(age)
	}
	tag, err := db.Exec(ctx, `UPDATE storefronts SET age_gate = $2::smallint, updated_at = now() WHERE workspace_id = $1`, workspaceID, v)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
