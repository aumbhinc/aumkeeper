package repository

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
)

// readySet fingerprints a set of products by their IDs, in any order. The
// confirmation page carries it, and the step it confirms is refused when
// the set has changed since: the owner agreed to what the page listed, not
// to what an import added a minute later (#1639).
type readySet struct {
	n   int
	sum uint64
}

func (s *readySet) add(id int64) {
	x := uint64(id) + 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	s.n++
	s.sum += x ^ (x >> 31)
}

func (s readySet) String() string {
	return strconv.Itoa(s.n) + "-" + strconv.FormatUint(s.sum, 16)
}

// PublishCounts says where every active product stands with the online
// store (#1639). Online, Ready and the four reasons in LeftOut never
// overlap and add up to all active products.
type PublishCounts struct {
	Online int
	// Ready would go online with PublishCatalog. ReadyNoStock of them have
	// no stock, so customers would see them as sold out. Seen fingerprints
	// exactly those products.
	Ready, ReadyNoStock int
	Seen                string
	// Why the others would be left out.
	AgeLimit int // the owner set a minimum age
	Looks    int // no age limit, but looks like tobacco, vapor or alcohol
	NoPrice  int
	// HeldCategory would be ready, but PublishCatalog holds their category
	// back because much of it is age-restricted or looks it. PublishCategory
	// still publishes them, once the owner has looked.
	HeldCategory int
	// Inactive counts drafts and inactive products, which are in none of
	// the figures above. Archived and discontinued ones aren't counted.
	Inactive int
	// Categories with something PublishCategory would add, in name order.
	Categories []PublishCategoryCount
}

// PublishCategoryCount is what PublishCategory would add for one category.
type PublishCategoryCount struct {
	Name           string // "" for products without a category
	Ready, NoStock int
	Seen           string // fingerprint of the Ready products
	// Held: PublishCatalog leaves this category out. Restricted is how many
	// of its products have an age limit or look age-restricted.
	Held       bool
	Restricted int
}

// LeftOut is how many active products a step for the whole catalog leaves
// out.
func (c PublishCounts) LeftOut() int { return c.AgeLimit + c.Looks + c.NoPrice + c.HeldCategory }

// SeesAgeRestricted says whether the catalog shows anything age-restricted
// or that looks it, a held category included: the products that hold it
// back may all be online already. It only chooses the words on the
// confirmation. The owner's tick is asked either way, because a catalog in
// which the look recognizes nothing may still be all lesser-known brands.
func (c PublishCounts) SeesAgeRestricted() bool { return c.AgeLimit+c.Looks+c.HeldCategory > 0 }

// Besides is the counts as they read on the confirmation for one category:
// a held category the owner is about to publish by name is no longer among
// those left out.
func (c PublishCounts) Besides(category string) PublishCounts {
	k := c.Category(category)
	if !k.Held {
		return c
	}
	c.HeldCategory -= k.Ready
	rest := make([]PublishCategoryCount, 0, len(c.Categories))
	for _, other := range c.Categories {
		if other.Name != category {
			rest = append(rest, other)
		}
	}
	c.Categories = rest
	return c
}

// HeldNames lists the held categories that have something to publish, for
// a sentence: "TOB, PKG BEV".
func (c PublishCounts) HeldNames() string {
	var names []string
	for _, k := range c.Categories {
		if k.Held {
			names = append(names, k.Name)
		}
	}
	return strings.Join(names, ", ")
}

// Category returns the counts of one category, zero when nothing is ready.
func (c PublishCounts) Category(name string) PublishCategoryCount {
	for _, k := range c.Categories {
		if k.Name == name {
			return k
		}
	}
	return PublishCategoryCount{Name: name, Seen: readySet{}.String()}
}

// CountPublishing counts a workspace's catalog by the same rules as
// publishBulk. It reads the whole catalog once and changes nothing.
func CountPublishing(ctx context.Context, db CommerceDB, workspaceID int) (PublishCounts, error) {
	var c PublishCounts
	rows, err := db.Query(ctx, `
		SELECT id, name, category, brand, status = 'active', online_published, min_age IS NOT NULL,
		COALESCE(NULLIF(online_price,0), price) > 0, CASE WHEN track_stock THEN stock_quantity > 0 ELSE NOT sold_out END
		FROM products WHERE workspace_id=$1 AND status IN ('active','draft','inactive')
	`, workspaceID)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	type product struct {
		id                                           int64
		category                                     string
		active, online, aged, looks, priced, stocked bool
	}
	var all []product
	// The same tally as publishBulk: every active product with a category.
	var tally domain.CategoryAgeTally
	for rows.Next() {
		var name, brand string
		var p product
		if err := rows.Scan(&p.id, &name, &p.category, &brand, &p.active, &p.online, &p.aged, &p.priced, &p.stocked); err != nil {
			return PublishCounts{}, err
		}
		if p.active {
			p.looks = domain.LooksAgeRestricted(name, p.category, brand) != ""
			tally.Add(p.category, p.aged || p.looks)
		}
		all = append(all, p)
	}
	if err := rows.Err(); err != nil {
		return PublishCounts{}, err
	}
	byName := map[string]*PublishCategoryCount{}
	sets := map[string]*readySet{}
	var ready readySet
	for _, p := range all {
		switch {
		case !p.active:
			c.Inactive++
		case p.online:
			c.Online++
		case p.aged:
			c.AgeLimit++
		case p.looks:
			c.Looks++
		case !p.priced:
			c.NoPrice++
		default:
			k := byName[p.category]
			if k == nil {
				k = &PublishCategoryCount{Name: p.category, Held: tally.Held(p.category), Restricted: tally.Restricted(p.category)}
				byName[p.category] = k
				sets[p.category] = &readySet{}
			}
			k.Ready++
			sets[p.category].add(p.id)
			if !p.stocked {
				k.NoStock++
			}
			if k.Held {
				c.HeldCategory++
			} else {
				c.Ready++
				ready.add(p.id)
				if !p.stocked {
					c.ReadyNoStock++
				}
			}
		}
	}
	c.Seen = ready.String()
	for name, k := range byName {
		k.Seen = sets[name].String()
		c.Categories = append(c.Categories, *k)
	}
	sort.Slice(c.Categories, func(i, j int) bool { return c.Categories[i].Name < c.Categories[j].Name })
	return c, nil
}
