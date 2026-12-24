package repository

// Go Online (#1192, founder directive 20 Dec 2026, "Complete the customer
// journey"): one owner-approved action that takes a business from "signed
// up and added products" to "a public link to share". It saves a unique web
// address made from the business name, shows the owner's active products in
// the store, and switches the store on.
//
// It is a showcase first. A product with a price is shown for pickup; one
// without a price is shown as a quote item ("Price on request", Request a
// quote, #1192 WP06), with no pickup, stock or cart. Ordering still needs
// everything it needed before: a public pickup address
// (Storefront.PickupLocationReady), a price, stock and the ordering switch
// on this server. The cart, checkout and order queries are unchanged.

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// GoOnlineResult is what Go Online did.
type GoOnlineResult struct {
	Slug string
	// Created is true when the store was set up by this call.
	Created bool
	// ProductsShown is how many products this call put in the store.
	ProductsShown int64
}

// reservedSlugs mirror the storefronts table's CHECK constraint.
var reservedSlugs = map[string]bool{"www": true, "api": true, "admin": true, "app": true, "mail": true, "auth": true, "support": true, "shop": true, "dashboard": true, "static": true, "assets": true}

// SlugFromName makes a web address from a business name: lowercase ASCII
// letters and digits, "&" read as "and", anything else a single hyphen, at
// most 63 characters, no hyphen at either end. It returns "" when nothing
// usable is left (a name in another script, say) or the result is reserved.
func SlugFromName(name string) string {
	var b strings.Builder
	hyphen := false
	for _, r := range strings.ToLower(strings.ReplaceAll(name, "&", " and ")) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			hyphen = false
		case r == '\'' || r == '’':
			// "Joe's Glass" is joes-glass, not joe-s-glass.
		default:
			if b.Len() > 0 && !hyphen {
				b.WriteByte('-')
				hyphen = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	if reservedSlugs[s] {
		return ""
	}
	return s
}

// slugCandidates is base, then base-2 … base-50, each cut to fit 63
// characters. With no usable base it is store-<workspace>.
func slugCandidates(base string, workspaceID int) []string {
	if base == "" {
		base = "store-" + strconv.Itoa(workspaceID)
	}
	out := []string{base}
	for n := 2; n <= 50; n++ {
		suffix := "-" + strconv.Itoa(n)
		b := base
		if len(b)+len(suffix) > 63 {
			b = strings.TrimRight(b[:63-len(suffix)], "-")
		}
		out = append(out, b+suffix)
	}
	// Always unique: workspace IDs are.
	return append(out, "store-"+strconv.Itoa(workspaceID))
}

// ErrNoFreeStoreAddress means every candidate address was taken.
var ErrNoFreeStoreAddress = errors.New("no free web address for this store")

// GoOnline sets up and switches on the workspace's store. The caller must
// have checked that the signed-in user owns or administers the workspace,
// and the owner must have pressed Go Online: this is the owner's approval
// to publish. An existing store keeps its address, name and details. When
// no product is in the store yet, every active product is shown: at its
// online price, else its shop price, for pickup; with neither, as a quote
// item at price 0 ("Price on request").
// Products already chosen for the store are left as the owner set them.
// Age-restricted products stay offline (#1164): publishing one would break
// products_age_restricted_offline and refuse the whole Go Online.
// An unclaimed prospect workspace is refused by the database (23514).
func GoOnline(ctx context.Context, db txBeginner, workspaceID int) (GoOnlineResult, error) {
	var res GoOnlineResult
	if workspaceID <= 0 {
		return res, errors.New("invalid storefront workspace")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1 FOR UPDATE`, workspaceID).Scan(&name); err != nil {
		return res, err
	}
	res.Slug, res.Created, err = ensureStorefront(ctx, tx, workspaceID, name)
	if err != nil {
		return res, err
	}

	var shown int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id=$1 AND online_published AND status='active'`, workspaceID).Scan(&shown); err != nil {
		return res, err
	}
	if shown == 0 {
		tag, err := tx.Exec(ctx, `
			UPDATE products SET online_published=TRUE,
			online_price=COALESCE(NULLIF(online_price,0), NULLIF(price,0), 0),
			online_pickup=(COALESCE(NULLIF(online_price,0), NULLIF(price,0)) IS NOT NULL),
			online_inquiry=(COALESCE(NULLIF(online_price,0), NULLIF(price,0)) IS NULL),
			updated_at=now()
			WHERE workspace_id=$1 AND status='active' AND NOT online_published
			AND min_age IS NULL`, workspaceID)
		if err != nil {
			return res, err
		}
		res.ProductsShown = tag.RowsAffected()
	}
	if _, err := tx.Exec(ctx, `UPDATE storefronts SET enabled=TRUE, updated_at=now() WHERE workspace_id=$1`, workspaceID); err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

// ensureStorefront returns the workspace's store address, creating the
// store, still hidden, from the business name when there is none. It runs
// inside the caller's transaction, which must hold the workspace's row lock.
func ensureStorefront(ctx context.Context, tx pgx.Tx, workspaceID int, name string) (slug string, created bool, err error) {
	err = tx.QueryRow(ctx, `SELECT slug FROM storefronts WHERE workspace_id=$1 FOR UPDATE`, workspaceID).Scan(&slug)
	if err == nil {
		return slug, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	for _, candidate := range slugCandidates(SlugFromName(name), workspaceID) {
		// ON CONFLICT handles current addresses. A retired address
		// collides in the AFTER trigger instead (migration 000049).
		// Use a savepoint so that error only rolls back this attempt.
		var tag pgconn.CommandTag
		err := pgx.BeginFunc(ctx, tx, func(attempt pgx.Tx) error {
			var insertErr error
			tag, insertErr = attempt.Exec(ctx, `
				INSERT INTO storefronts (workspace_id, slug, display_name, enabled)
				VALUES ($1,$2,$3,FALSE) ON CONFLICT DO NOTHING`, workspaceID, candidate, name)
			return insertErr
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "storefront_slug_claims_pkey" {
				continue
			}
			return "", false, err
		}
		if tag.RowsAffected() == 1 {
			return candidate, true, nil
		}
	}
	return "", false, ErrNoFreeStoreAddress
}

// PublicProductByID is one product of an enabled store, for its own page
// (#1192 WP03): exactly the products its catalog lists. Anything else, a
// product of another store included, is pgx.ErrNoRows.
func PublicProductByID(ctx context.Context, db CommerceDB, store Storefront, productID int) (PublicProduct, error) {
	var p PublicProduct
	err := db.QueryRow(ctx, `
		SELECT p.id,p.name,p.description,p.category,(p.online_price*100)::bigint,
		p.online_pickup,p.online_delivery,p.online_shipping,p.online_inquiry,
		COALESCE(EXTRACT(EPOCH FROM i.updated_at)::bigint,0),p.variant,(CASE WHEN p.track_stock THEN p.stock_quantity>0 ELSE NOT p.sold_out END)
		FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id
		LEFT JOIN product_images i ON i.product_id=p.id AND i.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3
		AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL
		AND p.min_age IS NULL
	`, store.Slug, store.WorkspaceID, productID).Scan(&p.ID, &p.Name, &p.Description, &p.Category, &p.PriceCents,
		&p.Pickup, &p.Delivery, &p.Shipping, &p.Inquiry, &p.PhotoVersion, &p.Variant, &p.InStock)
	return p, err
}

// StoreProductLinks lists up to 50 products customers see in the
// workspace's store, for the owner's share links.
func StoreProductLinks(ctx context.Context, db CommerceDB, workspaceID int) ([]PublicProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT id,name,variant FROM products
		WHERE workspace_id=$1 AND online_published AND status='active' AND online_price IS NOT NULL
		AND min_age IS NULL
		ORDER BY id LIMIT 50`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PublicProduct, 0)
	for rows.Next() {
		var p PublicProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.Variant); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
