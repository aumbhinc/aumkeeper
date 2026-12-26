package repository

import (
	"context"
	"errors"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Publishing many products at once. Every such step goes through
// publishBulk, the only place that puts more than one product online, so
// none can forget what it leaves out: products with an age limit (#1164),
// and products with none that look like tobacco, vapor or alcohol (#1594).
// The owner decides about those one at a time, on the product's own page.
// A step for the whole catalog also leaves out the rest of a category that
// is largely such products (#1639): the look goes by names and misses
// brands it doesn't know. The owner publishes that category by name.

// BulkPublish is what a bulk step did.
type BulkPublish struct {
	Added int64
	// LeftOut counts products left out only because they look like
	// tobacco, vapor or alcohol and have no age limit.
	LeftOut int
	// Held counts products a whole-catalog step left out only because
	// their category is held back (domain.CategoryAgeTally).
	Held int
}

// LeftOutProduct is one product a bulk step left out, and why.
type LeftOutProduct struct {
	ID   int
	Name string
	Look domain.AgeLook
}

// PublishCatalog puts every active, priced product that isn't online yet
// into the store for pickup, at its online price or else its shop price,
// except those publishBulk leaves out. It requires prior owner
// authorization.
func PublishCatalog(ctx context.Context, db CommerceDB, workspaceID int) (BulkPublish, error) {
	return publishBulk(ctx, db, workspaceID, nil, nil, false)
}

// PublishCategory is PublishCatalog for one category, spelled exactly as
// on the products; "" is the products without one (#1639).
func PublishCategory(ctx context.Context, db CommerceDB, workspaceID int, category string) (BulkPublish, error) {
	return publishBulk(ctx, db, workspaceID, nil, &category, false)
}

// PublishProducts is PublishCatalog for the products an owner chose after
// reviewing them (issue 436): the same rules, only those IDs, at most 100.
// IDs from another workspace, or of products already online, without a
// price or age-restricted, are skipped.
func PublishProducts(ctx context.Context, db CommerceDB, workspaceID int, ids []int) (BulkPublish, error) {
	if len(ids) == 0 {
		return BulkPublish{}, nil
	}
	if len(ids) > 100 {
		return BulkPublish{}, errors.New("too many products")
	}
	want := make([]int64, len(ids))
	for i, id := range ids {
		want[i] = int64(id)
	}
	return publishBulk(ctx, db, workspaceID, want, nil, false)
}

// bulkCandidate is a product a bulk step may publish, as it was read.
type bulkCandidate struct {
	id                    int64
	name, category, brand string
}

// bulkCandidates are the active, unmarked products not online yet: those
// with a price, or with quotes also those without. nil ids means all, and a
// nil category every category.
func bulkCandidates(ctx context.Context, db CommerceDB, workspaceID int, ids []int64, category *string, quotes bool) ([]bulkCandidate, error) {
	rows, err := db.Query(ctx, `
		SELECT id, name, category, brand FROM products
		WHERE workspace_id=$1 AND status='active' AND NOT online_published AND min_age IS NULL
		AND ($2::boolean OR COALESCE(NULLIF(online_price,0), price) > 0)
		AND ($3::boolean OR id = ANY($4::bigint[]))
		AND ($5::text IS NULL OR category = $5::text)
		ORDER BY id
	`, workspaceID, quotes, ids == nil, ids, category)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (bulkCandidate, error) {
		var c bulkCandidate
		err := r.Scan(&c.id, &c.name, &c.category, &c.brand)
		return c, err
	})
}

// categoryAgeTally counts the workspace's active products by category:
// those with an age limit or that look age-restricted, and all of them.
func categoryAgeTally(ctx context.Context, db CommerceDB, workspaceID int) (domain.CategoryAgeTally, error) {
	var tally domain.CategoryAgeTally
	rows, err := db.Query(ctx, `
		SELECT name, category, brand, min_age IS NOT NULL FROM products
		WHERE workspace_id=$1 AND status='active' AND category <> ''
	`, workspaceID)
	if err != nil {
		return tally, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, category, brand string
		var aged bool
		if err := rows.Scan(&name, &category, &brand, &aged); err != nil {
			return domain.CategoryAgeTally{}, err
		}
		tally.Add(category, aged || domain.LooksAgeRestricted(name, category, brand) != "")
	}
	if err := rows.Err(); err != nil {
		return domain.CategoryAgeTally{}, err
	}
	return tally, nil
}

// publishBulk publishes the candidates that don't look age-restricted, for
// pickup at their price. With quotes, a product without a price is shown as
// a quote item instead of skipped. With neither ids nor a category it is a
// step for the whole catalog, which also leaves out the held categories.
//
// The update repeats every condition and compares the name, category and
// brand with what was read, in one statement. A product that is renamed,
// marked or archived in between is therefore skipped, never published on
// an old reading.
func publishBulk(ctx context.Context, db CommerceDB, workspaceID int, ids []int64, category *string, quotes bool) (BulkPublish, error) {
	var res BulkPublish
	if workspaceID <= 0 {
		return res, errors.New("invalid storefront workspace")
	}
	all, err := bulkCandidates(ctx, db, workspaceID, ids, category, quotes)
	if err != nil {
		return res, err
	}
	// Products the owner chose, and a category the owner named, are theirs
	// to decide. Only a step for everything holds categories back.
	var tally domain.CategoryAgeTally
	if ids == nil && category == nil && len(all) > 0 {
		if tally, err = categoryAgeTally(ctx, db, workspaceID); err != nil {
			return res, err
		}
	}
	var okIDs []int64
	var names, categories, brands []string
	for _, c := range all {
		if domain.LooksAgeRestricted(c.name, c.category, c.brand) != "" {
			res.LeftOut++
			continue
		}
		if tally.Held(c.category) {
			res.Held++
			continue
		}
		okIDs = append(okIDs, c.id)
		names, categories, brands = append(names, c.name), append(categories, c.category), append(brands, c.brand)
	}
	if len(okIDs) == 0 {
		return res, nil
	}
	var tag pgconn.CommandTag
	err = trackWentOnline(ctx, db, workspaceID, func() (err error) {
		tag, err = db.Exec(ctx, `
		UPDATE products p SET online_published=TRUE,
		online_price=COALESCE(NULLIF(p.online_price,0), NULLIF(p.price,0), 0),
		online_pickup=(COALESCE(NULLIF(p.online_price,0), NULLIF(p.price,0)) IS NOT NULL),
		online_inquiry=CASE WHEN $2::boolean THEN COALESCE(NULLIF(p.online_price,0), NULLIF(p.price,0)) IS NULL ELSE p.online_inquiry END,
		updated_at=now()
		FROM unnest($3::bigint[], $4::text[], $5::text[], $6::text[]) AS seen(id, name, category, brand)
		WHERE p.workspace_id=$1 AND p.id=seen.id AND p.status='active' AND NOT p.online_published AND p.min_age IS NULL
		AND ($2::boolean OR COALESCE(NULLIF(p.online_price,0), p.price) > 0)
		AND p.name=seen.name AND p.category=seen.category AND p.brand=seen.brand
	`, workspaceID, quotes, okIDs, names, categories, brands)
		return err
	})
	if err != nil {
		return BulkPublish{}, err
	}
	res.Added = tag.RowsAffected()
	return res, nil
}

// LeftOutOfBulk lists the products a bulk step would leave out now: how
// many, and the first limit of them. A product drops off once the owner
// sets its age limit or puts it online. It reads the whole catalog, so
// call it only right after a bulk step that left something out.
func LeftOutOfBulk(ctx context.Context, db CommerceDB, workspaceID int, quotes bool, limit int) (int, []LeftOutProduct, error) {
	all, err := bulkCandidates(ctx, db, workspaceID, nil, nil, quotes)
	if err != nil {
		return 0, nil, err
	}
	total := 0
	var first []LeftOutProduct
	for _, c := range all {
		look := domain.LooksAgeRestricted(c.name, c.category, c.brand)
		if look == "" {
			continue
		}
		total++
		if len(first) < limit {
			first = append(first, LeftOutProduct{ID: int(c.id), Name: c.name, Look: look})
		}
	}
	return total, first, nil
}

// ReleasedByEdit names the products that saving edited would let the next
// step for everything put online, although their category keeps them back now
// (domain.ReleasedByEdit). It only reads.
func ReleasedByEdit(ctx context.Context, db CommerceDB, workspaceID int, edited domain.PublishState) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT id, name, category, brand, status='active', online_published, min_age IS NOT NULL
		FROM products WHERE workspace_id=$1 ORDER BY lower(name), id
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (p domain.PublishState, err error) {
		err = r.Scan(&p.ID, &p.Name, &p.Category, &p.Brand, &p.Active, &p.Online, &p.AgeLimited)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	return domain.ReleasedByEdit(all, edited), nil
}

// AgeQuestion is what a product looks like when the owner should be asked
// about its age limit before it goes online: it isn't online yet, has no
// age limit and looks age-restricted. Otherwise "", also for a product
// that isn't in the workspace.
func AgeQuestion(ctx context.Context, db CommerceDB, workspaceID, productID int) (domain.AgeLook, error) {
	var name, category, brand string
	err := db.QueryRow(ctx, `
		SELECT name, category, brand FROM products
		WHERE workspace_id=$1 AND id=$2 AND min_age IS NULL AND NOT online_published
	`, workspaceID, productID).Scan(&name, &category, &brand)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return domain.LooksAgeRestricted(name, category, brand), nil
}
