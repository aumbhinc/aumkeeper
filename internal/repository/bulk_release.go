package repository

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"aumkeeper/internal/domain"
)

// Publishing the whole catalog keeps back products that look age-restricted
// and the categories that hold many of them (bulk_publish.go), and both are
// read from the category. So a change of many categories at once could let a
// product go online that the owner never looked at (#1699): one moved out of
// such a category, or one left in it after others left or joined. Such a
// change is refused, by the same rule that publishing uses.

// Released is what a change of categories would stop keeping back: offline
// products without an age limit.
type Released struct {
	Count      int
	First      []ReleasedProduct // the first ReleasedNames by name
	Categories []string          // the categories they are kept back in now
}

// ReleasedProduct is one of them.
type ReleasedProduct struct {
	ID   int
	Name string
}

// ReleasedNames is how many are named.
const ReleasedNames = 20

func (r *Released) Error() string {
	return fmt.Sprintf("the change would stop keeping %d products back from publishing", r.Count)
}

type releaseProduct struct {
	id                    int
	name, category, brand string
	active, online, aged  bool
}

// releaseCatalog reads the whole catalog. With lock, its rows are held until
// the transaction ends, so none moves between this reading and the change.
func releaseCatalog(ctx context.Context, db rowQueryer, workspaceID int, lock bool) ([]releaseProduct, error) {
	sql := `SELECT id, name, category, brand, status = 'active', online_published, min_age IS NOT NULL
		FROM products WHERE workspace_id = $1 ORDER BY id`
	if lock {
		sql += ` FOR NO KEY UPDATE`
	}
	rows, err := db.Query(ctx, sql, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	defer rows.Close()
	var out []releaseProduct
	for rows.Next() {
		var p releaseProduct
		if err := rows.Scan(&p.id, &p.name, &p.category, &p.brand, &p.active, &p.online, &p.aged); err != nil {
			return nil, fmt.Errorf("scan catalog: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	return out, nil
}

// releasedBy is what putting each product of to in its new category would
// stop keeping back, or nil. A product that isn't active yet counts too: it
// can be put on sale later.
func releasedBy(catalog []releaseProduct, to map[int]string) *Released {
	after := func(p releaseProduct) string {
		if c, ok := to[p.id]; ok {
			return c
		}
		return p.category
	}
	var was, will domain.CategoryAgeTally
	for _, p := range catalog {
		if p.active {
			tallyActive(&was, p.name, p.category, p.brand, p.aged)
			tallyActive(&will, p.name, after(p), p.brand, p.aged)
		}
	}
	var out []releaseProduct
	for _, p := range catalog {
		if p.online || p.aged {
			continue
		}
		look, held := keptBack(was, p.name, p.category, p.brand)
		if !look && !held {
			continue
		}
		if look, held = keptBack(will, p.name, after(p), p.brand); !look && !held {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].name) < strings.ToLower(out[j].name) })
	r := &Released{Count: len(out)}
	for _, p := range out {
		if len(r.First) < ReleasedNames {
			r.First = append(r.First, ReleasedProduct{ID: p.id, Name: p.name})
		}
		if p.category != "" && !slices.Contains(r.Categories, p.category) {
			r.Categories = append(r.Categories, p.category)
		}
	}
	slices.Sort(r.Categories)
	return r
}

func (c BulkChange) targets() map[int]string {
	to := make(map[int]string, len(c.IDs))
	for i, id := range c.IDs {
		to[id] = c.Categories[i]
	}
	return to
}

func (r *productRepository) BulkReleased(ctx context.Context, workspaceID int, change BulkChange) (*Released, error) {
	if change.Offline || len(change.IDs) == 0 {
		// Taking offline moves nothing between categories, and the rule does
		// not count what is online.
		return nil, nil
	}
	catalog, err := releaseCatalog(ctx, r.repos.DB, workspaceID, false)
	if err != nil {
		return nil, err
	}
	return releasedBy(catalog, change.targets()), nil
}
