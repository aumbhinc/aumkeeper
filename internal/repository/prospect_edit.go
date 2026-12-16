package repository

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrProspectInvalid means an admin edit failed validation. Nothing was saved.
var ErrProspectInvalid = errors.New("invalid prospect edit")

type ProspectEditItem struct {
	ProductID                   int
	Name, Category, Description string
	HistoricalPriceCents        *int64
}

type ProspectEdit struct {
	ProspectInput
	Hours []domain.PickupInterval
	Items []ProspectEditItem
}

func okText(s string, max int) bool {
	return utf8.RuneCountInString(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// lockProspect locks an unclaimed workspace; ErrNotProspect for any other.
func lockProspect(ctx context.Context, tx pgx.Tx, ws int) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT unclaimed FROM workspaces WHERE id=$1 FOR UPDATE`, ws).Scan(&ok); err != nil || !ok {
		return ErrNotProspect
	}
	return nil
}

// EditProspectInfo changes the business's name, address, phone, time zone,
// category and weekly hours. Hours reuse the store's pickup hours table.
// The workspace stays unclaimed, hidden and unpublished.
func EditProspectInfo(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, in ProspectInput, hours []domain.PickupInterval) error {
	in.Name, in.Address = strings.TrimSpace(in.Name), strings.TrimSpace(in.Address)
	in.Phone, in.TimeZone, in.Category = strings.TrimSpace(in.Phone), strings.TrimSpace(in.TimeZone), strings.TrimSpace(in.Category)
	if in.Name == "" || in.Address == "" || !okText(in.Name, 120) || !okText(in.Address, 320) ||
		!okText(in.Phone, 40) || !okText(in.Category, 64) || len(hours) > 28 {
		return ErrProspectInvalid
	}
	if in.TimeZone == "" || in.TimeZone == "Local" || len(in.TimeZone) > 64 {
		return ErrProspectInvalid
	}
	if _, err := time.LoadLocation(in.TimeZone); err != nil {
		return ErrProspectInvalid
	}
	for _, h := range hours {
		if !h.Valid() {
			return ErrProspectInvalid
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	delegated, err := lockEditable(ctx, tx, ws, "info")
	if err != nil {
		return err
	}
	var old ProspectInput
	if err := tx.QueryRow(ctx, `
		SELECT w.name, COALESCE(s.pickup_address,''), COALESCE(s.public_phone,''), w.time_zone, w.industry
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id WHERE w.id=$1`, ws).
		Scan(&old.Name, &old.Address, &old.Phone, &old.TimeZone, &old.Category); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE workspaces SET name=$2, industry=$3, time_zone=$4 WHERE id=$1`, ws, in.Name, in.Category, in.TimeZone); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE storefronts SET display_name=$2, pickup_address=$3, public_phone=$4, updated_at=now() WHERE workspace_id=$1`, ws, in.Name, in.Address, in.Phone); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM storefront_pickup_hours WHERE workspace_id=$1`, ws); err != nil {
		return err
	}
	for _, h := range hours {
		if _, err := tx.Exec(ctx, `INSERT INTO storefront_pickup_hours (workspace_id, weekday, opens_minute, closes_minute) VALUES ($1,$2,$3,$4)`,
			ws, int(h.Weekday), h.Opens, h.Closes); err != nil {
			return err
		}
	}
	var changed []string
	for k, ch := range map[string]bool{"name": old.Name != in.Name, "address": old.Address != in.Address, "phone": old.Phone != in.Phone,
		"time_zone": old.TimeZone != in.TimeZone, "category": old.Category != in.Category} {
		if ch {
			changed = append(changed, k)
		}
	}
	if err := audit(ctx, tx, ws, admin, "edit_info", map[string]any{"changed": changed, "hours_days": len(hours), "delegated": delegated}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// EditProspectItem changes an item's name, category, description and its
// unconfirmed reference price. The price goes only to
// prospect_menu_items.historical_price_cents.
func EditProspectItem(ctx context.Context, pool *pgxpool.Pool, admin string, ws, product int, name, category, description string, priceCents *int64) error {
	name, category, description = strings.TrimSpace(name), strings.TrimSpace(category), strings.TrimSpace(description)
	if name == "" || !okText(name, 120) || !okText(category, 64) || !okText(description, 1000) ||
		(priceCents != nil && (*priceCents < 0 || *priceCents > 100000000)) {
		return ErrProspectInvalid
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	delegated, err := lockEditable(ctx, tx, ws, "catalog")
	if err != nil {
		return err
	}
	var oldName, oldCat, oldDesc string
	var oldPrice *int64
	err = tx.QueryRow(ctx, `
		SELECT p.name, p.category, p.description, m.historical_price_cents
		FROM prospect_menu_items m JOIN products p ON p.id=m.product_id AND p.workspace_id=m.workspace_id
		WHERE m.workspace_id=$1 AND m.product_id=$2 AND p.status<>'archived' FOR UPDATE OF p, m`, ws, product).Scan(&oldName, &oldCat, &oldDesc, &oldPrice)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotProspect
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET name=$3, category=$4, description=$5, updated_at=now() WHERE id=$1 AND workspace_id=$2`, product, ws, name, category, description); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE prospect_menu_items SET historical_price_cents=$3 WHERE workspace_id=$1 AND product_id=$2`, ws, product, priceCents); err != nil {
		return err
	}
	priceChanged := (oldPrice == nil) != (priceCents == nil) || (oldPrice != nil && *oldPrice != *priceCents)
	if err := audit(ctx, tx, ws, admin, "edit_item", map[string]any{"product_id": product,
		"name": oldName != name, "category": oldCat != category, "description": oldDesc != description, "reference_price": priceChanged, "delegated": delegated}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RemoveProspectItem archives an item (products.status = archived). The row
// stays for history and is hidden from the preview. Under a support
// delegation a live (published) item cannot be removed: only the owner takes
// a live item down.
func RemoveProspectItem(ctx context.Context, pool *pgxpool.Pool, admin string, ws, product int) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	delegated, err := lockEditable(ctx, tx, ws, "catalog")
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE products p SET status='archived', updated_at=now()
		FROM prospect_menu_items m
		WHERE m.workspace_id=$1 AND m.product_id=$2 AND p.id=m.product_id AND p.workspace_id=m.workspace_id AND p.status<>'archived'
		  AND (NOT $3 OR NOT p.online_published)`, ws, product, delegated)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotProspect
	}
	if err := audit(ctx, tx, ws, admin, "remove_item", map[string]any{"product_id": product, "delegated": delegated}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ProspectForEdit loads the editable view (hours and active items with ids).
func ProspectForEdit(ctx context.Context, pool *pgxpool.Pool, ws int) (ProspectPreview, []domain.PickupInterval, []ProspectEditItem, error) {
	p, err := loadProspectHeader(ctx, pool, ws)
	if err != nil {
		return p, nil, nil, err
	}
	hours, err := prospectHours(ctx, pool, ws)
	if err != nil {
		return p, nil, nil, err
	}
	rows, err := pool.Query(ctx, `
		SELECT p.id, p.name, p.category, p.description, m.historical_price_cents
		FROM prospect_menu_items m JOIN products p ON p.id=m.product_id AND p.workspace_id=m.workspace_id
		WHERE m.workspace_id=$1 AND p.status<>'archived' ORDER BY p.category, p.name`, ws)
	if err != nil {
		return p, nil, nil, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProspectEditItem, error) {
		var i ProspectEditItem
		err := r.Scan(&i.ProductID, &i.Name, &i.Category, &i.Description, &i.HistoricalPriceCents)
		return i, err
	})
	return p, hours, items, err
}

func loadProspectHeader(ctx context.Context, pool *pgxpool.Pool, ws int) (ProspectPreview, error) {
	p := ProspectPreview{ID: ws}
	err := pool.QueryRow(ctx, `
		SELECT w.name, COALESCE(s.pickup_address,''), COALESCE(s.public_phone,''), w.time_zone, w.industry
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id
		WHERE w.id=$1 AND (w.unclaimed OR `+anyDelegation+`)`, ws).Scan(&p.Name, &p.Address, &p.Phone, &p.TimeZone, &p.Category)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotProspect
	}
	return p, err
}

func prospectHours(ctx context.Context, pool *pgxpool.Pool, ws int) ([]domain.PickupInterval, error) {
	rows, err := pool.Query(ctx, `SELECT weekday, opens_minute, closes_minute FROM storefront_pickup_hours WHERE workspace_id=$1 ORDER BY weekday, opens_minute`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.PickupInterval, error) {
		var h domain.PickupInterval
		var d int
		err := r.Scan(&d, &h.Opens, &h.Closes)
		h.Weekday = time.Weekday(d)
		return h, err
	})
}

// ProspectHours is the saved weekly hours of an unclaimed workspace.
func ProspectHours(ctx context.Context, pool *pgxpool.Pool, ws int) ([]domain.PickupInterval, error) {
	return prospectHours(ctx, pool, ws)
}

// anyDelegation is true for a workspace (alias w) with an active delegation.
const anyDelegation = `EXISTS (SELECT 1 FROM support_delegations d WHERE d.workspace_id=w.id AND d.revoked_at IS NULL AND d.expires_at>now())`
