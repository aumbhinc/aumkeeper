package repository

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Owner review and activation of a claimed business (#870). Reference
// prices are never copied: only prices the owner types become selling
// prices, and only priced items are published, through the same publish and
// storefront code the rest of the app uses.

var ErrNothingToPublish = errors.New("no priced items to publish")

// ErrOnlyAgeChecks: every priced item looks like tobacco, vapor or alcohol
// and has no age limit, so turning the store on would show nothing (#1594).
var ErrOnlyAgeChecks = errors.New("every priced item needs an age check")

type ReviewItem struct {
	ProductID      int
	Name, Category string
	RefCents       *int64
	PriceCents     int64
	Published      bool
}

// ReviewNeeded is true for a business that came from an owner claim and
// whose store is not on yet.
func ReviewNeeded(ctx context.Context, pool *pgxpool.Pool, ws int) bool {
	var yes bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ownership_claims WHERE workspace_id=$1 AND accepted_at IS NOT NULL)
		AND NOT COALESCE((SELECT enabled FROM storefronts WHERE workspace_id=$1), true)`, ws).Scan(&yes)
	return err == nil && yes
}

// ReviewItems lists the business's imported items with reference and
// selling prices. ErrNotProspect unless the workspace came from a claim.
func ReviewItems(ctx context.Context, pool *pgxpool.Pool, ws int) ([]ReviewItem, bool, error) {
	var claimed, live bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ownership_claims WHERE workspace_id=$1 AND accepted_at IS NOT NULL),
		COALESCE((SELECT enabled FROM storefronts WHERE workspace_id=$1), false)`, ws).Scan(&claimed, &live); err != nil {
		return nil, false, err
	}
	if !claimed {
		return nil, false, ErrNotProspect
	}
	rows, err := pool.Query(ctx, `
		SELECT p.id, p.name, p.category, m.historical_price_cents, (p.price*100)::bigint, p.online_published
		FROM prospect_menu_items m JOIN products p ON p.id=m.product_id AND p.workspace_id=m.workspace_id
		WHERE m.workspace_id=$1 AND p.status<>'archived' ORDER BY p.category, p.name`, ws)
	if err != nil {
		return nil, false, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReviewItem, error) {
		var i ReviewItem
		err := r.Scan(&i.ProductID, &i.Name, &i.Category, &i.RefCents, &i.PriceCents, &i.Published)
		return i, err
	})
	return items, live, err
}

func lockOwnedClaimed(ctx context.Context, tx pgx.Tx, userID, ws int) error {
	var unclaimed, owner, fromClaim bool
	if err := tx.QueryRow(ctx, `SELECT unclaimed FROM workspaces WHERE id=$1 FOR UPDATE`, ws).Scan(&unclaimed); err != nil || unclaimed {
		return ErrNotProspect
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ownership_claims WHERE workspace_id=$1 AND accepted_at IS NOT NULL)`, ws).Scan(&fromClaim); err != nil || !fromClaim {
		return ErrNotProspect
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id=$1 AND user_id=$2 AND role='owner')`, ws, userID).Scan(&owner); err != nil || !owner {
		return ErrNotProspect
	}
	return nil
}

// MaxOwnerPriceCents is the highest selling price SetOwnerPrices takes.
const MaxOwnerPriceCents = 100000000

// SetOwnerPrices saves the owner's own selling prices (cents, > 0) for
// imported items. Items not in the map are untouched.
func SetOwnerPrices(ctx context.Context, pool *pgxpool.Pool, userID int, email string, ws int, prices map[int]int64) (int, error) {
	for _, c := range prices {
		if c <= 0 || c > MaxOwnerPriceCents {
			return 0, ErrProspectInvalid
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockOwnedClaimed(ctx, tx, userID, ws); err != nil {
		return 0, err
	}
	n := 0
	for id, c := range prices {
		tag, err := tx.Exec(ctx, `
			UPDATE products p SET price=$3::numeric/100, online_price=$3::numeric/100, updated_at=now()
			FROM prospect_menu_items m
			WHERE p.id=$2 AND p.workspace_id=$1 AND m.product_id=p.id AND m.workspace_id=p.workspace_id AND p.status<>'archived'`, ws, id, c)
		if err != nil {
			return 0, err
		}
		n += int(tag.RowsAffected())
	}
	if err := audit(ctx, tx, ws, email, "owner_set_prices", map[string]any{"items": n}); err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// ActivateStore publishes the owner-priced imported items and turns the
// store on, in one transaction, with the app's own publish and storefront
// functions. It returns what it published and left out.
func ActivateStore(ctx context.Context, pool *pgxpool.Pool, userID int, email string, ws int) (BulkPublish, error) {
	var done BulkPublish
	tx, err := pool.Begin(ctx)
	if err != nil {
		return done, err
	}
	defer tx.Rollback(ctx)
	if err := lockOwnedClaimed(ctx, tx, userID, ws); err != nil {
		return done, err
	}
	rows, err := tx.Query(ctx, `
		SELECT p.id FROM prospect_menu_items m JOIN products p ON p.id=m.product_id AND p.workspace_id=m.workspace_id
		WHERE m.workspace_id=$1 AND p.status='active' AND NOT p.online_published AND p.price > 0`, ws)
	if err != nil {
		return done, err
	}
	ids, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (int, error) {
		var id int
		return id, r.Scan(&id)
	})
	if err != nil {
		return done, err
	}
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM products p JOIN prospect_menu_items m ON m.product_id=p.id WHERE p.workspace_id=$1 AND p.online_published AND p.status='active'`, ws).Scan(&live); err != nil {
		return done, err
	}
	if len(ids) == 0 && live == 0 {
		return done, ErrNothingToPublish
	}
	if len(ids) > 0 {
		if done, err = PublishProducts(ctx, tx, ws, ids); err != nil {
			return done, err
		}
		if done.Added == 0 && done.LeftOut > 0 && live == 0 {
			return done, ErrOnlyAgeChecks
		}
	}
	if err := PublishPickupStorefront(ctx, tx, ws); err != nil {
		return done, err
	}
	if err := audit(ctx, tx, ws, email, "activated", map[string]any{"published": done.Added, "by": strings.ToLower(email)}); err != nil {
		return done, err
	}
	return done, tx.Commit(ctx)
}
