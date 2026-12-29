package repository

import (
	"context"
	"errors"
	"strings"

	"aumkeeper/internal/domain"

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
	// Inquiry: customers can ask for a quote (#1192 WP06). An item sold
	// only this way needs no pickup and may show "price on request" (0).
	Inquiry bool
	// ShowOnly confirms the owner chose to show the item with no way to
	// order or ask (#1499). It is not stored: it only lets
	// SaveOnlinePublishing tell that choice from a form that lost its boxes.
	ShowOnly bool
}

// Selling modes (#1499): how customers buy an item in the online store.
// SellOrderOrQuote exists because an item could already have both.
const (
	SellOrder        = "order"
	SellQuote        = "quote"
	SellShow         = "show"
	SellOrderOrQuote = "order_or_quote"
)

// Mode is the selling mode the saved settings amount to.
func (p OnlinePublishing) Mode() string {
	order := p.Pickup || p.Delivery || p.Shipping
	switch {
	case order && p.Inquiry:
		return SellOrderOrQuote
	case order:
		return SellOrder
	case p.Inquiry:
		return SellQuote
	}
	return SellShow
}

// WithMode returns p sold the way mode says; ok is false for an unknown
// mode. Price, visibility and any delivery or shipping setting of an item
// that stays orderable are kept.
func (p OnlinePublishing) WithMode(mode string) (OnlinePublishing, bool) {
	p.ShowOnly = false
	switch mode {
	case SellOrder:
		p.Pickup, p.Inquiry = true, false
	case SellOrderOrQuote:
		p.Pickup, p.Inquiry = true, true
	case SellQuote:
		p.Pickup, p.Delivery, p.Shipping, p.Inquiry = false, false, false, true
	case SellShow:
		p.Pickup, p.Delivery, p.Shipping, p.Inquiry = false, false, false, false
		p.ShowOnly = true
	default:
		return p, false
	}
	return p, true
}

// Orderable reports whether a published item can be ordered or asked
// about in some way.
func (p OnlinePublishing) Orderable() bool {
	return p.Pickup || p.Delivery || p.Shipping || p.Inquiry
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
		p.online_pickup, p.online_delivery, p.online_shipping, p.online_inquiry,
		COALESCE(s.slug,''), COALESCE(s.enabled,FALSE)
		FROM products p LEFT JOIN storefronts s ON s.workspace_id=p.workspace_id
		WHERE p.workspace_id=$1 AND p.id=$2
	`, workspaceID, productID).Scan(&p.Published, &p.PriceCents, &p.Pickup, &p.Delivery, &p.Shipping, &p.Inquiry, &p.Slug, &p.StoreEnabled)
	return p, err
}

// SaveOnlinePublishing requires prior owner authorization.
func SaveOnlinePublishing(ctx context.Context, db CommerceDB, workspaceID, productID int, p OnlinePublishing) error {
	if workspaceID <= 0 || productID <= 0 || p.PriceCents < 0 || p.PriceCents > 999999999999 || (p.Published && !p.Orderable() && !p.ShowOnly) {
		return errors.New("invalid publishing settings")
	}
	var tag pgconn.CommandTag
	err := trackWentOnline(ctx, db, workspaceID, func() (err error) {
		tag, err = db.Exec(ctx, `
		UPDATE products SET online_published=$3, online_price=$4::numeric/100,
		online_pickup=$5, online_delivery=$6, online_shipping=$7, online_inquiry=$8, updated_at=now()
		WHERE workspace_id=$1 AND id=$2
	`, workspaceID, productID, p.Published, p.PriceCents, p.Pickup, p.Delivery, p.Shipping, p.Inquiry)
		return err
	})
	if err != nil {
		// An age-restricted product cannot be published (#1164).
		return ageRestrictedViolation(err)
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// PricedQuoteItem is a product customers can only ask about although it has
// an online price (#1499).
type PricedQuoteItem struct {
	ID         int
	Name       string
	PriceCents int64
	InStock    bool

	category, brand string
}

const pricedQuoteItems = `workspace_id=$1 AND status='active' AND online_published AND online_inquiry
	AND NOT online_pickup AND NOT online_delivery AND NOT online_shipping
	AND online_price > 0 AND min_age IS NULL`

// PricedQuoteItems lists up to 100 of them, for the owner to choose from,
// and counts those left out because they look like tobacco, vapor or alcohol.
func PricedQuoteItems(ctx context.Context, db CommerceDB, workspaceID int) (items []PricedQuoteItem, leftOut int, err error) {
	return pricedQuotes(ctx, db, workspaceID, nil)
}

// CountPricedQuoteItems counts every item PricedQuoteItems would offer,
// without its limit of 100, for the notice that leads there (#1664).
func CountPricedQuoteItems(ctx context.Context, db CommerceDB, workspaceID int) (n int, err error) {
	rows, err := db.Query(ctx, `SELECT name, category, brand FROM products WHERE `+pricedQuoteItems, workspaceID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, category, brand string
		if err := rows.Scan(&name, &category, &brand); err != nil {
			return 0, err
		}
		if domain.LooksAgeRestricted(name, category, brand) == "" {
			n++
		}
	}
	return n, rows.Err()
}

// pricedQuotes reads them, all or only ids, and counts instead of returning
// those that look like tobacco, vapor or alcohol: a bulk step leaves those
// out (#1594), and the owner changes them one at a time.
func pricedQuotes(ctx context.Context, db CommerceDB, workspaceID int, ids []int64) (items []PricedQuoteItem, leftOut int, err error) {
	rows, err := db.Query(ctx, `SELECT id, name, category, brand, (online_price*100)::bigint, `+hasSome+`
		FROM products p WHERE `+pricedQuoteItems+` AND ($2::bigint[] IS NULL OR id = ANY($2::bigint[])) ORDER BY id`, workspaceID, ids)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PricedQuoteItem
		if err := rows.Scan(&p.ID, &p.Name, &p.category, &p.brand, &p.PriceCents, &p.InStock); err != nil {
			return nil, 0, err
		}
		if domain.LooksAgeRestricted(p.Name, p.category, p.brand) != "" {
			leftOut++
		} else if len(items) < 100 {
			items = append(items, p)
		}
	}
	return items, leftOut, rows.Err()
}

// TakeOrdersFor lets customers order the priced quote items the owner chose,
// for pickup at the online price they already show. Prices never change. An
// ID that is another business's, no longer a priced quote item, or looks like
// tobacco, vapor or alcohol is skipped. It requires prior owner authorization.
func TakeOrdersFor(ctx context.Context, db CommerceDB, workspaceID int, ids []int) (int64, error) {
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
	items, _, err := pricedQuotes(ctx, db, workspaceID, want)
	if err != nil {
		return 0, err
	}
	var okIDs []int64
	var names, categories, brands []string
	for _, p := range items {
		okIDs = append(okIDs, int64(p.ID))
		names, categories, brands = append(names, p.Name), append(categories, p.category), append(brands, p.brand)
	}
	// The same item as was read: one renamed in between is skipped.
	tag, err := db.Exec(ctx, `UPDATE products SET online_pickup=TRUE, online_inquiry=FALSE, updated_at=now()
		WHERE `+pricedQuoteItems+` AND (id, name, category, brand) IN
			(SELECT * FROM unnest($2::bigint[], $3::text[], $4::text[], $5::text[]))`, workspaceID, okIDs, names, categories, brands)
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
	// Inquiry: the store takes quote requests for it (#1192 WP06).
	Inquiry bool
	// PhotoVersion changes when the picture does; 0 means no picture.
	PhotoVersion int64
	// Variant is the size or option of a product that has one ("" if none).
	Variant string
	// InStock is whether any can be ordered now. The count stays private.
	InStock bool
	// NotCounted is set instead of InStock when the store has not said how
	// many it has yet: it can't be ordered, but it isn't sold out.
	NotCounted bool
}

// PublicCatalog returns a bounded page of published products for an enabled slug.
func PublicCatalog(ctx context.Context, db CommerceDB, store Storefront, afterID int) ([]PublicProduct, error) {
	return PublicCatalogFiltered(ctx, db, store, CatalogFilter{AfterID: afterID})
}

// CatalogFilter narrows a store's public catalog (issue 522). Search holds
// what a customer typed: every word must appear in the product's name,
// description or category, in any case. Category, when set, must match
// exactly. Empty fields mean no filter.
type CatalogFilter struct {
	AfterID  int
	Search   string
	Category string
	// Page and ReadyOnly are for PublicCatalogPage (#1729): the page to
	// list, from 1, and whether to leave out what can't be ordered now.
	Page      int
	ReadyOnly bool
}

// CatalogPageSize is how many products one page of a store lists (#1729).
// It divides by 2, 3, 4 and 6, so the last row of a full page is whole at
// every width.
const CatalogPageSize = 36

// hasSome is the one rule, as SQL on a product p, for "the store has some":
// stock above 0, or a made-to-order dish (#1158) that isn't marked sold out.
const hasSome = `(CASE WHEN p.track_stock THEN p.stock_quantity>0 ELSE NOT p.sold_out END)`

// orderableNow is the one rule, as SQL on a product p, for "a customer can
// put this in a cart now": it is sold online in some way and the store has
// said it has some. The storefront lists these first and counts them. The
// cart and checkout make the same test on stock themselves.
const orderableNow = `((p.online_pickup OR p.online_delivery OR p.online_shipping) AND ` + hasSome + `)`

// publishedIn is the products customers may see in the enabled store with
// slug $1 and workspace $2, as SQL after "FROM".
const publishedIn = `products p JOIN storefronts s ON s.workspace_id=p.workspace_id
	WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.online_published AND p.status='active'
	AND p.online_price IS NOT NULL`

// CategoryCount is how many published products a category has, how many of
// them can be ordered now, and how many are offered online in any way (to
// order or to ask about), in stock or not.
type CategoryCount struct{ All, Ready, Offered int }

// PublicCategoryCounts counts a store's published products by category
// ("" is the products without one) and in all, for the category tiles and
// the "Ready to order" choice (#1729). Stock counts stay private: only how
// many products have any.
func PublicCategoryCounts(ctx context.Context, db CommerceDB, store Storefront) (by map[string]CategoryCount, all CategoryCount, err error) {
	rows, err := db.Query(ctx, `SELECT p.category, count(*), count(*) FILTER (WHERE `+orderableNow+`),
		count(*) FILTER (WHERE p.online_pickup OR p.online_delivery OR p.online_shipping OR p.online_inquiry)
		FROM `+publishedIn+` GROUP BY p.category`, store.Slug, store.WorkspaceID)
	if err != nil {
		return nil, all, err
	}
	defer rows.Close()
	by = map[string]CategoryCount{}
	for rows.Next() {
		var name string
		var c CategoryCount
		if err := rows.Scan(&name, &c.All, &c.Ready, &c.Offered); err != nil {
			return nil, CategoryCount{}, err
		}
		by[name] = c
		all.All += c.All
		all.Ready += c.Ready
		all.Offered += c.Offered
	}
	// Part of the counts would read as all of them: none, with the error.
	if err := rows.Err(); err != nil {
		return nil, CategoryCount{}, err
	}
	return by, all, nil
}

// PublicCatalogPage is one page of a store's published products with the
// same search and category filter as PublicCatalogFiltered, in the order a
// shopper needs (#1729): what can be ordered now first, then what the store
// takes questions about, then the rest; with a photo before without; then
// by name. total is how many products match on every page together. A page
// past the last is empty, with total 0.
func PublicCatalogPage(ctx context.Context, db CommerceDB, store Storefront, f CatalogFilter) (products []PublicProduct, total int, err error) {
	page := max(f.Page, 1)
	rows, err := db.Query(ctx, `
		SELECT p.id,p.name,p.description,p.category,(p.online_price*100)::bigint,
		p.online_pickup,p.online_delivery,p.online_shipping,p.online_inquiry,
		COALESCE(EXTRACT(EPOCH FROM i.updated_at)::bigint,0),p.variant,`+hasSome+`,`+neverCounted("$3")+`,
		count(*) OVER ()
		FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id
		LEFT JOIN product_images i ON i.product_id=p.id AND i.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.workspace_id=$3 AND s.enabled AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM unnest($4::text[]) AS w(pattern)
			WHERE NOT (p.name ILIKE w.pattern OR p.description ILIKE w.pattern OR p.category ILIKE w.pattern))
		AND ($5::text = '' OR p.category = $5::text)
		AND (NOT $6::boolean OR `+orderableNow+`)
		ORDER BY CASE WHEN `+orderableNow+` THEN 0 WHEN p.online_inquiry THEN 1 ELSE 2 END,
			i.product_id IS NULL, lower(p.name), p.id
		LIMIT $7 OFFSET $2
	`, store.Slug, (page-1)*CatalogPageSize, store.WorkspaceID, searchPatterns(f.Search), strings.TrimSpace(f.Category), f.ReadyOnly, CatalogPageSize)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	products = make([]PublicProduct, 0, CatalogPageSize)
	for rows.Next() {
		var p PublicProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Category, &p.PriceCents, &p.Pickup, &p.Delivery, &p.Shipping, &p.Inquiry, &p.PhotoVersion, &p.Variant, &p.InStock, &p.NotCounted, &total); err != nil {
			return nil, 0, err
		}
		products = append(products, p)
	}
	return products, total, rows.Err()
}

// likeEscaper makes typed text literal inside an ILIKE pattern.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// searchPatterns turns typed text into one ILIKE pattern per word, at most
// eight words of at most 64 characters each.
func searchPatterns(search string) []string {
	words := strings.Fields(search)
	if len(words) > 8 {
		words = words[:8]
	}
	out := make([]string, 0, len(words))
	for _, w := range words {
		if r := []rune(w); len(r) > 64 {
			w = string(r[:64])
		}
		out = append(out, "%"+likeEscaper.Replace(w)+"%")
	}
	return out
}

// PublicCatalogFiltered is PublicCatalog with a search and category filter,
// 100 products a page in ID order (AfterID is the last ID of the page
// before).
func PublicCatalogFiltered(ctx context.Context, db CommerceDB, store Storefront, f CatalogFilter) ([]PublicProduct, error) {
	rows, err := db.Query(ctx, `
		SELECT p.id,p.name,p.description,p.category,(p.online_price*100)::bigint,
		p.online_pickup,p.online_delivery,p.online_shipping,p.online_inquiry,
		COALESCE(EXTRACT(EPOCH FROM i.updated_at)::bigint,0),p.variant,`+hasSome+`,`+neverCounted("$3")+`
		FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id
		LEFT JOIN product_images i ON i.product_id=p.id AND i.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.workspace_id=$3 AND s.enabled AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL AND p.id>$2
		AND NOT EXISTS (SELECT 1 FROM unnest($4::text[]) AS w(pattern)
			WHERE NOT (p.name ILIKE w.pattern OR p.description ILIKE w.pattern OR p.category ILIKE w.pattern))
		AND ($5::text = '' OR p.category = $5::text)
		ORDER BY p.id LIMIT 100
	`, store.Slug, f.AfterID, store.WorkspaceID, searchPatterns(f.Search), strings.TrimSpace(f.Category))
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

// PublicCategories lists the categories of a store's published products,
// for the catalog's category filter.
func PublicCategories(ctx context.Context, db CommerceDB, store Storefront) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT DISTINCT p.category FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL AND p.category <> ''
		ORDER BY 1 LIMIT 50
	`, store.Slug, store.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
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
