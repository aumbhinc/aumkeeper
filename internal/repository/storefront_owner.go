package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The functions in this file serve the owner's own store pages. They take a
// workspace ID from an authorized owner session, never from a public
// request, and work whether or not the store is live.

// SaveStorefrontDetails saves the store's name, address, description and
// contact email without changing whether it is live. A new store starts
// hidden, so saving details never publishes it.
func SaveStorefrontDetails(ctx context.Context, db CommerceDB, workspaceID int, s Storefront) error {
	if workspaceID <= 0 || s.WorkspaceID != workspaceID {
		return errors.New("invalid storefront workspace")
	}
	_, err := db.Exec(ctx, `
		INSERT INTO storefronts (workspace_id, slug, display_name, description, contact_email,
			pickup_address, public_phone, arrival_instructions, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,FALSE)
		ON CONFLICT (workspace_id) DO UPDATE SET slug=EXCLUDED.slug,
		display_name=EXCLUDED.display_name, description=EXCLUDED.description,
		contact_email=EXCLUDED.contact_email, pickup_address=EXCLUDED.pickup_address,
		public_phone=EXCLUDED.public_phone, arrival_instructions=EXCLUDED.arrival_instructions,
		legacy_pickup=storefronts.legacy_pickup AND EXCLUDED.pickup_address='', updated_at=now()
	`, workspaceID, s.Slug, s.DisplayName, s.Description, s.ContactEmail, s.PickupAddress, s.PublicPhone, s.ArrivalInstructions)
	return err
}

// SetStorefrontLive puts the workspace's store live or makes it private.
// It returns pgx.ErrNoRows if the workspace has no store yet.
func SetStorefrontLive(ctx context.Context, db CommerceDB, workspaceID int, live bool) error {
	return setStorefrontLive(ctx, db, workspaceID, live, false)
}

// PublishPickupStorefront requires an address in the same statement that
// publishes, so a concurrent details edit cannot pass a stale check.
func PublishPickupStorefront(ctx context.Context, db CommerceDB, workspaceID int) error {
	return setStorefrontLive(ctx, db, workspaceID, true, true)
}

func setStorefrontLive(ctx context.Context, db CommerceDB, workspaceID int, live, requireAddress bool) error {
	if workspaceID <= 0 {
		return errors.New("invalid storefront workspace")
	}
	var tag pgconn.CommandTag
	err := trackWentOnline(ctx, db, workspaceID, func() (err error) {
		tag, err = db.Exec(ctx, `UPDATE storefronts
		SET enabled=$2, legacy_pickup=legacy_pickup AND $2, updated_at=now()
		WHERE workspace_id=$1 AND (NOT $3 OR pickup_address <> '')`, workspaceID, live, requireAddress)
		return err
	})
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	if requireAddress {
		if _, err := OwnerStorefront(ctx, db, workspaceID); err != nil {
			return err
		}
		return ErrPickupAddressRequired
	}
	return pgx.ErrNoRows
}

// OwnerStorefront returns the workspace's store, live or hidden
// (pgx.ErrNoRows if there is none).
func OwnerStorefront(ctx context.Context, db StorefrontQueryer, workspaceID int) (Storefront, error) {
	return scanStorefront(db.QueryRow(ctx, storefrontProjection+` WHERE s.workspace_id = $1`, workspaceID))
}

// StorefrontProductCount is how many products customers would see in the
// workspace's store.
func StorefrontProductCount(ctx context.Context, db StorefrontQueryer, workspaceID int) (int, error) {
	var n int
	err := db.QueryRow(ctx, `
		SELECT count(*) FROM products
		WHERE workspace_id=$1 AND online_published AND status='active' AND online_price IS NOT NULL
	`, workspaceID).Scan(&n)
	return n, err
}

// PreviewCatalog is PublicCatalog for the owner's preview: the same
// products, prices and pickup details, also while the store is hidden.
func PreviewCatalog(ctx context.Context, db CommerceDB, workspaceID, afterID int) ([]PublicProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT p.id,p.name,p.description,p.category,(p.online_price*100)::bigint,
		p.online_pickup,p.online_delivery,p.online_shipping,p.online_inquiry,
		COALESCE(EXTRACT(EPOCH FROM i.updated_at)::bigint,0),p.variant,p.stock_quantity>0,`+neverCounted("$1")+`
		FROM products p
		LEFT JOIN product_images i ON i.product_id=p.id AND i.workspace_id=p.workspace_id
		WHERE p.workspace_id=$1 AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL AND p.id>$2
		ORDER BY p.id LIMIT 100
	`, workspaceID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PublicProduct, 0)
	for rows.Next() {
		var p PublicProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Category, &p.PriceCents, &p.Pickup, &p.Delivery, &p.Shipping, &p.Inquiry, &p.PhotoVersion, &p.Variant, &p.InStock, &p.NotCounted); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PreviewPhoto is PublicPhoto for the owner's preview: a published
// product's picture in the owner's own workspace, also while the store is
// hidden. pgx.ErrNoRows otherwise.
func PreviewPhoto(ctx context.Context, db CommerceDB, workspaceID, productID int) (data []byte, contentType string, err error) {
	err = db.QueryRow(ctx, `
		SELECT COALESCE(i.thumb,i.data), CASE WHEN i.thumb IS NULL THEN i.content_type ELSE 'image/jpeg' END
		FROM product_images i
		JOIN products p ON p.id=i.product_id AND p.workspace_id=i.workspace_id
		WHERE p.workspace_id=$1 AND p.id=$2 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL
	`, workspaceID, productID).Scan(&data, &contentType)
	return data, contentType, err
}
