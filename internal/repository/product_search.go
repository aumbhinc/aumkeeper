package repository

import (
	"context"
	"fmt"
	"strings"

	"aumkeeper/internal/domain"
)

// What part of a catalog a ProductQuery shows (the products page's tabs).
const (
	ShowActive   = "active"
	ShowInactive = "inactive"
	ShowRestock  = "restock"
	// ShowUncounted is the active products nobody has counted yet.
	ShowUncounted = "uncounted"
	// ShowNoPhoto, ShowNoPrice and ShowBelowCost are active products with no
	// picture, with a price of 0, and priced under their recorded cost
	// (#1670). Only those who may see cost may ask for ShowBelowCost.
	ShowNoPhoto   = "nophoto"
	ShowNoPrice   = "noprice"
	ShowBelowCost = "belowcost"
)

// Those three in SQL, on a product p joined to its picture as i. A cost of 0
// means none is recorded, so such a product is never below cost.
const (
	noPhoto   = `i.product_id IS NULL`
	noPrice   = `p.price = 0`
	belowCost = `(p.cost > 0 AND p.price < p.cost)`
)

// ProductQuery asks for one page of a workspace's catalog, so a page never
// has to load (or send) all of it (#1391). The zero value of each filter
// means "any".
type ProductQuery struct {
	// Text is found anywhere in the name, SKU, barcodes, pack SKUs, brand,
	// category, family and the other words the pages search, ignoring case.
	Text     string
	Category string
	Family   string
	Show     string // one of the Show constants, or "" for all
	IDs      []int  // only these products
	// Sort is "price-desc", "price-asc", "stock-asc" or by name.
	Sort string
	// ForSale is the New sale page: active products only, codes of packs
	// no longer sold don't count, the category is matched as written, and
	// an exact code, then an exact name, comes before other matches.
	ForSale       bool
	Limit, Offset int
	// After, when not 0, is a product: only those that follow it by name.
	After int
}

// ProductTotals are the whole catalog's numbers on the products page.
type ProductTotals struct {
	Total, Active, Restock, NoReorderLevel, OutOfStock int
	Uncounted                                          int // active, not counted yet
	NoPhoto, NoPrice, BelowCost                        int // active ones
	CostValue, RetailValue                             float64
}

// onReorderList is domain.Product.OnReorderList in SQL, on a product p of the
// workspace in $1.
var onReorderList = `(p.status = 'active' AND (p.stock_quantity <= 0 OR (p.reorder_level > 0 AND p.stock_quantity <= p.reorder_level)) AND NOT ` + neverCounted("$1") + `)`

// productWhere is the products q asks for, as SQL conditions on a product p
// joined to its workspace w, picture i and family f, with the arguments they
// use and what to order by before the name. $1 is the workspace. The list and
// the changes made to "everything in the list" (#1699) both use it.
func productWhere(workspaceID int, q ProductQuery) ([]string, []any, string) {
	args := []any{workspaceID}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where := []string{"p.workspace_id = $1"}
	order := ""

	if q.IDs != nil {
		where = append(where, "p.id = ANY("+arg(q.IDs)+"::bigint[])")
	}
	if q.ForSale {
		where = append(where, "p.status = 'active'")
	}
	switch q.Show {
	case ShowActive:
		where = append(where, "p.status = 'active'")
	case ShowInactive:
		where = append(where, "p.status <> 'active'")
	case ShowRestock:
		where = append(where, onReorderList)
	case ShowUncounted:
		where = append(where, "p.status = 'active'", neverCounted("$1"))
	case ShowNoPhoto:
		where = append(where, "p.status = 'active'", noPhoto)
	case ShowNoPrice:
		where = append(where, "p.status = 'active'", noPrice)
	case ShowBelowCost:
		where = append(where, "p.status = 'active'", belowCost)
	}
	if q.After != 0 {
		// A product that is gone leaves nothing to follow: start over.
		where = append(where, "COALESCE((lower(p.name), p.id) > (SELECT lower(a.name), a.id FROM products a WHERE a.workspace_id = $1 AND a.id = "+arg(q.After)+"), true)")
	}
	if q.Category != "" {
		if q.ForSale {
			where = append(where, "p.category = "+arg(q.Category))
		} else {
			where = append(where, "lower(btrim(p.category)) = lower("+arg(q.Category)+")")
		}
	}
	if q.Family != "" {
		where = append(where, "lower(f.name) = lower("+arg(q.Family)+")")
	}
	if text := strings.TrimSpace(q.Text); text != "" {
		t := arg(text)
		codes := `SELECT c.product_id FROM product_codes c LEFT JOIN product_packs k ON k.id = c.pack_id WHERE c.workspace_id = $1`
		words := `concat_ws(' ', p.name, p.sku, p.category, p.brand, f.name, p.variant, p.manufacturer, p.part_number,
			(SELECT string_agg(a.key || ': ' || a.value, ' ') FROM jsonb_each_text(p.attributes) a))`
		if q.ForSale {
			codes += ` AND (c.pack_id IS NULL OR k.active)`
			// shown is the name as the sale page writes it for a variant.
			shown := `(p.name || ' · ' || p.variant)`
			words = `concat_ws(' ', p.name, p.sku, p.category, p.brand, f.name, p.variant, p.part_number,
				CASE WHEN p.variant <> '' THEN ` + shown + ` END)`
			order = `(upper(p.sku) = upper(` + t + `) OR p.id IN (` + codes + ` AND upper(c.code) = upper(` + t + `))) DESC,
				(lower(p.name) = lower(` + t + `) OR lower(` + shown + `) = lower(` + t + `)) DESC, `
		}
		where = append(where, `(strpos(lower(`+words+`), lower(`+t+`)) > 0
			OR p.id IN (`+codes+` AND strpos(lower(c.code), lower(`+t+`)) > 0))`)
	}
	switch q.Sort {
	case "price-desc":
		order += "p.price DESC, "
	case "price-asc":
		order += "p.price, "
	case "stock-asc":
		order += "p.stock_quantity, "
	}
	return where, args, order
}

func (r *productRepository) Search(ctx context.Context, workspaceID int, q ProductQuery) ([]domain.Product, int, error) {
	where, args, order := productWhere(workspaceID, q)
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+productColumns+`, count(*) OVER ()
		FROM products p
		JOIN workspaces w ON w.id = p.workspace_id
		LEFT JOIN product_images i ON i.product_id = p.id
		LEFT JOIN product_families f ON f.workspace_id = p.workspace_id AND f.id = p.family_id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+order+`lower(p.name), p.id
		LIMIT `+arg(q.Limit)+` OFFSET `+arg(q.Offset), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("search products: %w", err)
	}
	defer rows.Close()
	var out []domain.Product
	total := 0
	for rows.Next() {
		var p domain.Product
		if err := rows.Scan(append(productDest(&p), &total)...); err != nil {
			return nil, 0, fmt.Errorf("scan product: %w", err)
		}
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("search products: %w", err)
	}
	return out, total, loadCatalogExtras(ctx, r.repos.DB, workspaceID, out)
}

func (r *productRepository) Totals(ctx context.Context, workspaceID int) (ProductTotals, error) {
	var t ProductTotals
	err := r.repos.DB.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE p.status = 'active'),
		       count(*) FILTER (WHERE `+onReorderList+`),
		       count(*) FILTER (WHERE p.status = 'active' AND p.reorder_level <= 0),
		       count(*) FILTER (WHERE p.stock_quantity <= 0 AND NOT `+neverCounted("$1")+`),
		       count(*) FILTER (WHERE p.status = 'active' AND `+neverCounted("$1")+`),
		       count(*) FILTER (WHERE p.status = 'active' AND `+noPhoto+`),
		       count(*) FILTER (WHERE p.status = 'active' AND `+noPrice+`),
		       count(*) FILTER (WHERE p.status = 'active' AND `+belowCost+`),
		       COALESCE(sum(p.cost * p.stock_quantity) FILTER (WHERE p.stock_quantity > 0), 0)::float8,
		       COALESCE(sum(p.price * p.stock_quantity) FILTER (WHERE p.stock_quantity > 0), 0)::float8
		FROM products p LEFT JOIN product_images i ON i.product_id = p.id
		WHERE p.workspace_id = $1`, workspaceID).
		Scan(&t.Total, &t.Active, &t.Restock, &t.NoReorderLevel, &t.OutOfStock, &t.Uncounted,
			&t.NoPhoto, &t.NoPrice, &t.BelowCost, &t.CostValue, &t.RetailValue)
	if err != nil {
		return ProductTotals{}, fmt.Errorf("total products: %w", err)
	}
	return t, nil
}

func (r *productRepository) Categories(ctx context.Context, workspaceID int, forSale bool) ([]string, error) {
	// The products page treats "Drinks" and "drinks" as one, named as on
	// the first product; the sale page lists active products' as written.
	sql := `SELECT DISTINCT ON (lower(btrim(category))) btrim(category) FROM products
		WHERE workspace_id = $1 AND btrim(category) <> ''
		ORDER BY lower(btrim(category)), lower(name), id`
	if forSale {
		sql = `SELECT DISTINCT category FROM products
			WHERE workspace_id = $1 AND status = 'active' AND category <> '' ORDER BY category`
	}
	rows, err := r.repos.DB.Query(ctx, sql, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list product categories: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("scan product category: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
