package repository

import (
	"context"

	"aumkeeper/internal/shopaum"
)

// shopAumLimit bounds what Aum reads of one store. It is above the largest
// catalog the import takes.
const shopAumLimit = 20000

// PublicCatalogIndex is the names of everything customers can see in an
// enabled store, for Aum to search (#1746): the same products as its
// catalog pages and nothing else about them. No cost, stock count or note
// is read.
func PublicCatalogIndex(ctx context.Context, db CommerceDB, store Storefront) ([]shopaum.Product, error) {
	rows, err := db.Query(ctx, `SELECT p.id, p.name, p.variant, p.brand, p.category, (p.online_pickup AND p.stock_quantity > 0)
		FROM `+publishedIn+` AND p.min_age IS NULL ORDER BY p.id LIMIT $3`, store.Slug, store.WorkspaceID, shopAumLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shopaum.Product
	for rows.Next() {
		var p shopaum.Product
		if err := rows.Scan(&p.ID, &p.Name, &p.Variant, &p.Brand, &p.Category, &p.Ready); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
