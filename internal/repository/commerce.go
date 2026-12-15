package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type CommerceDB interface {
	StorefrontQueryer
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// SaveStorefront requires a workspace ID from an authorized owner session,
// never from a public request. Authorization is the caller's responsibility.
func SaveStorefront(ctx context.Context, db CommerceDB, workspaceID int, s Storefront) error {
	if workspaceID <= 0 || s.WorkspaceID != workspaceID {
		return errors.New("invalid storefront workspace")
	}
	_, err := db.Exec(ctx, `
		INSERT INTO storefronts (workspace_id, slug, display_name, description, contact_email, enabled,
			pickup_address, public_phone, arrival_instructions)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (workspace_id) DO UPDATE SET slug=EXCLUDED.slug,
		display_name=EXCLUDED.display_name, description=EXCLUDED.description,
		contact_email=EXCLUDED.contact_email, enabled=EXCLUDED.enabled,
		pickup_address=EXCLUDED.pickup_address, public_phone=EXCLUDED.public_phone,
		arrival_instructions=EXCLUDED.arrival_instructions,
		legacy_pickup=storefronts.legacy_pickup AND EXCLUDED.enabled AND EXCLUDED.pickup_address='', updated_at=now()
	`, workspaceID, s.Slug, s.DisplayName, s.Description, s.ContactEmail, s.Enabled, s.PickupAddress, s.PublicPhone, s.ArrivalInstructions)
	return err
}

type OnlinePublishing struct {
	Published  bool
	PriceCents int64
	Pickup     bool
	Delivery   bool
	Shipping   bool
}

// ProductOnline is how one product appears in its workspace's online store.
type ProductOnline struct {
	OnlinePublishing
	Slug         string // empty until the store is set up
	StoreEnabled bool
}

// GetProductOnline requires prior owner authorization.
func GetProductOnline(ctx context.Context, db CommerceDB, workspaceID, productID int) (ProductOnline, error) {
	var p ProductOnline
	err := db.QueryRow(ctx, `
		SELECT p.online_published, COALESCE((p.online_price*100)::bigint,0),
		p.online_pickup, p.online_delivery, p.online_shipping,
		COALESCE(s.slug,''), COALESCE(s.enabled,FALSE)
		FROM products p LEFT JOIN storefronts s ON s.workspace_id=p.workspace_id
		WHERE p.workspace_id=$1 AND p.id=$2
	`, workspaceID, productID).Scan(&p.Published, &p.PriceCents, &p.Pickup, &p.Delivery, &p.Shipping, &p.Slug, &p.StoreEnabled)
	return p, err
}

// SaveOnlinePublishing requires prior owner authorization.
func SaveOnlinePublishing(ctx context.Context, db CommerceDB, workspaceID, productID int, p OnlinePublishing) error {
	if workspaceID <= 0 || productID <= 0 || p.PriceCents < 0 || p.PriceCents > 999999999999 || (p.Published && !p.Pickup && !p.Delivery && !p.Shipping) {
		return errors.New("invalid publishing settings")
	}
	tag, err := db.Exec(ctx, `
		UPDATE products SET online_published=$3, online_price=$4::numeric/100,
		online_pickup=$5, online_delivery=$6, online_shipping=$7, updated_at=now()
		WHERE workspace_id=$1 AND id=$2
	`, workspaceID, productID, p.Published, p.PriceCents, p.Pickup, p.Delivery, p.Shipping)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

// PublishCatalog puts every active, priced product that isn't online yet
// into the store for pickup, at its online price or else its shop price. It
// returns how many it added. It requires prior owner authorization.
func PublishCatalog(ctx context.Context, db CommerceDB, workspaceID int) (int64, error) {
	tag, err := db.Exec(ctx, `
		UPDATE products SET online_published=TRUE, online_price=COALESCE(NULLIF(online_price,0), price),
		online_pickup=TRUE, updated_at=now()
		WHERE workspace_id=$1 AND status='active' AND NOT online_published
		AND COALESCE(NULLIF(online_price,0), price) > 0
	`, workspaceID)
	return tag.RowsAffected(), err
}

// PublishProducts is PublishCatalog for the products an owner chose after
// reviewing them (issue 436): the same rules, only those IDs, at most 100.
// IDs from another workspace, or of products already online or without a
// price, are skipped.
func PublishProducts(ctx context.Context, db CommerceDB, workspaceID int, ids []int) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if len(ids) > 100 {
		return 0, errors.New("too many products")
	}
	want := make([]int64, len(ids))
	for i, id := range ids {
		want[i] = int64(id)
	}
	tag, err := db.Exec(ctx, `
		UPDATE products SET online_published=TRUE, online_price=COALESCE(NULLIF(online_price,0), price),
		online_pickup=TRUE, updated_at=now()
		WHERE workspace_id=$1 AND status='active' AND NOT online_published
		AND COALESCE(NULLIF(online_price,0), price) > 0 AND id = ANY($2::bigint[])
	`, workspaceID, want)
	return tag.RowsAffected(), err
}

// PublicProduct deliberately excludes costs, stock counts and internal notes.
type PublicProduct struct {
	ID          int
	Name        string
	Description string
	Category    string
	PriceCents  int64
	Pickup      bool
	Delivery    bool
	Shipping    bool
	// PhotoVersion changes when the picture does; 0 means no picture.
	PhotoVersion int64
}

// PublicCatalog returns a bounded page of published products for an enabled slug.
func PublicCatalog(ctx context.Context, db CommerceDB, store Storefront, afterID int) ([]PublicProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT p.id,p.name,p.description,p.category,(p.online_price*100)::bigint,
		p.online_pickup,p.online_delivery,p.online_shipping,
		COALESCE(EXTRACT(EPOCH FROM i.updated_at)::bigint,0)
		FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id
		LEFT JOIN product_images i ON i.product_id=p.id AND i.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.workspace_id=$3 AND s.enabled AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL AND p.id>$2
		ORDER BY p.id LIMIT 100
	`, store.Slug, afterID, store.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PublicProduct, 0)
	for rows.Next() {
		var p PublicProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Category, &p.PriceCents, &p.Pickup, &p.Delivery, &p.Shipping, &p.PhotoVersion); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PublicPhoto returns the picture of a product that an enabled store has
// published: the small copy when there is one. pgx.ErrNoRows otherwise.
func PublicPhoto(ctx context.Context, db CommerceDB, slug string, productID int) (data []byte, contentType string, err error) {
	err = db.QueryRow(ctx, `
		SELECT COALESCE(i.thumb,i.data), CASE WHEN i.thumb IS NULL THEN i.content_type ELSE 'image/jpeg' END
		FROM product_images i
		JOIN products p ON p.id=i.product_id AND p.workspace_id=i.workspace_id
		JOIN storefronts s ON s.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.enabled AND p.id=$2 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL
	`, slug, productID).Scan(&data, &contentType)
	return data, contentType, err
}
