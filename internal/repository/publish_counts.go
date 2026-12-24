package repository

import (
	"context"
	"sort"

	"aumkeeper/internal/domain"
)

// PublishCounts says where every active product stands with the online
// store (#1639). Online, Ready and the three reasons in LeftOut never
// overlap and add up to all active products.
type PublishCounts struct {
	Online int
	// Ready would go online with PublishCatalog. ReadyNoStock of them have
	// no stock, so customers would see them as sold out.
	Ready, ReadyNoStock int
	// Why the others would be left out.
	AgeLimit int // the owner set a minimum age
	Looks    int // no age limit, but looks like tobacco, vapor or alcohol
	NoPrice  int
	// Inactive counts drafts and inactive products, which are in none of
	// the figures above. Archived and discontinued ones aren't counted.
	Inactive int
	// Categories with something ready, in name order.
	Categories []PublishCategoryCount
}

// PublishCategoryCount is what PublishCategory would add for one category.
type PublishCategoryCount struct {
	Name           string // "" for products without a category
	Ready, NoStock int
}

// LeftOut is how many active products can't go online in a bulk step.
func (c PublishCounts) LeftOut() int { return c.AgeLimit + c.Looks + c.NoPrice }

// Category returns the counts of one category, zero when nothing is ready.
func (c PublishCounts) Category(name string) PublishCategoryCount {
	for _, k := range c.Categories {
		if k.Name == name {
			return k
		}
	}
	return PublishCategoryCount{Name: name}
}

// CountPublishing counts a workspace's catalog by the same rules as
// publishBulk. It reads the whole catalog once and changes nothing.
func CountPublishing(ctx context.Context, db CommerceDB, workspaceID int) (PublishCounts, error) {
	var c PublishCounts
	rows, err := db.Query(ctx, `
		SELECT name, category, brand, status = 'active', online_published, min_age IS NOT NULL,
		COALESCE(NULLIF(online_price,0), price) > 0, stock_quantity > 0
		FROM products WHERE workspace_id=$1 AND status IN ('active','draft','inactive')
	`, workspaceID)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	byName := map[string]*PublishCategoryCount{}
	for rows.Next() {
		var name, category, brand string
		var active, online, aged, priced, stocked bool
		if err := rows.Scan(&name, &category, &brand, &active, &online, &aged, &priced, &stocked); err != nil {
			return PublishCounts{}, err
		}
		switch {
		case !active:
			c.Inactive++
		case online:
			c.Online++
		case aged:
			c.AgeLimit++
		case domain.LooksAgeRestricted(name, category, brand) != "":
			c.Looks++
		case !priced:
			c.NoPrice++
		default:
			k := byName[category]
			if k == nil {
				k = &PublishCategoryCount{Name: category}
				byName[category] = k
			}
			c.Ready++
			k.Ready++
			if !stocked {
				c.ReadyNoStock++
				k.NoStock++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return PublishCounts{}, err
	}
	for _, k := range byName {
		c.Categories = append(c.Categories, *k)
	}
	sort.Slice(c.Categories, func(i, j int) bool { return c.Categories[i].Name < c.Categories[j].Name })
	return c, nil
}
