package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"aumkeeper/internal/prospectimport"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Prospect workspaces (#868): private, ownerless businesses created by
// AumKeeper staff. Callers must already have checked the admin gate; every
// function here also records the admin's email in prospect_audit and only
// ever touches workspaces flagged unclaimed.

var ErrNotProspect = errors.New("not an unclaimed prospect workspace")

type ProspectInput struct {
	Name, Address, Phone, TimeZone, Category string
}

type ProspectRow struct {
	ID       int
	Name     string
	Address  string
	Category string
	Products int
}

type ProspectItem struct {
	Name, Category, Source, Description string
	HistoricalPriceCents                *int64
}

type ProspectPreview struct {
	ID                                       int
	Name, Address, Phone, TimeZone, Category string
	HoursLines                               []string
	Items                                    []ProspectItem
}

func audit(ctx context.Context, tx pgx.Tx, ws int, admin, action string, detail map[string]any) error {
	admin = strings.ToLower(strings.TrimSpace(admin))
	if admin == "" {
		return errors.New("admin identity required")
	}
	b, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO prospect_audit (workspace_id, admin_email, action, detail) VALUES ($1,$2,$3,$4)`, ws, admin, action, b)
	return err
}

func CreateProspect(ctx context.Context, pool *pgxpool.Pool, admin string, in ProspectInput) (int, error) {
	in.Name, in.Address = strings.TrimSpace(in.Name), strings.TrimSpace(in.Address)
	in.Phone, in.TimeZone, in.Category = strings.TrimSpace(in.Phone), strings.TrimSpace(in.TimeZone), strings.TrimSpace(in.Category)
	if in.Name == "" || len(in.Name) > 120 || in.Address == "" || len(in.Address) > 320 || len(in.Phone) > 40 {
		return 0, errors.New("name and address required; fields too long")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int
	if err := tx.QueryRow(ctx, `
		INSERT INTO workspaces (name, industry, time_zone, unclaimed, created_by)
		VALUES ($1,$2,$3,true,NULL) RETURNING id`, in.Name, in.Category, in.TimeZone).Scan(&id); err != nil {
		return 0, err
	}
	// Hidden storefront: enabled stays false (the database refuses true).
	if _, err := tx.Exec(ctx, `
		INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address, public_phone)
		VALUES ($1,$2,$3,false,$4,$5)`, id, fmt.Sprintf("prospect-%d", id), in.Name, in.Address, in.Phone); err != nil {
		return 0, err
	}
	if err := audit(ctx, tx, id, admin, "create", map[string]any{"name": in.Name, "category": in.Category}); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

func ListProspects(ctx context.Context, pool *pgxpool.Pool) ([]ProspectRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT w.id, w.name, COALESCE(s.pickup_address,''), w.industry,
		       (SELECT count(*) FROM products p WHERE p.workspace_id = w.id AND p.status <> 'archived')
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id = w.id
		WHERE w.unclaimed ORDER BY w.id DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProspectRow, error) {
		var p ProspectRow
		err := r.Scan(&p.ID, &p.Name, &p.Address, &p.Category, &p.Products)
		return p, err
	})
}

func itemKey(category, name string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(category), " ")) + "\x00" + strings.ToLower(strings.Join(strings.Fields(name), " "))
	h := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(h[:8])
}

// ImportProspectDraft loads a validated draft into an unclaimed workspace.
// It is idempotent: items are matched by a stable key, so a re-import
// creates only missing items and never overwrites edits. Products are never
// published and never priced from historical prices.
func ImportProspectDraft(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, d prospectimport.Draft) (created, existing int, err error) {
	if err := d.Validate(); err != nil {
		return 0, 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT unclaimed FROM workspaces WHERE id=$1 FOR UPDATE`, ws).Scan(&ok); err != nil || !ok {
		return 0, 0, ErrNotProspect
	}
	for _, it := range d.Menu {
		key := itemKey(it.Category, it.Name)
		var pid int
		err := tx.QueryRow(ctx, `SELECT product_id FROM prospect_menu_items WHERE workspace_id=$1 AND item_key=$2`, ws, key).Scan(&pid)
		switch {
		case err == nil:
			// Already there: leave the admin's edits (name, category,
			// reference price) and any removal untouched.
			existing++
			continue
		case errors.Is(err, pgx.ErrNoRows):
			if err := tx.QueryRow(ctx, `
				INSERT INTO products (workspace_id, sku, name, category, price, online_published)
				VALUES ($1,$2,$3,$4,0,false) RETURNING id`, ws, "PROSPECT-"+strings.ToUpper(key), it.Name, it.Category).Scan(&pid); err != nil {
				return 0, 0, err
			}
			created++
		default:
			return 0, 0, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO prospect_menu_items (workspace_id, product_id, item_key, historical_price_cents, source)
			VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (workspace_id, item_key) DO UPDATE SET historical_price_cents=EXCLUDED.historical_price_cents, source=EXCLUDED.source`,
			ws, pid, key, it.HistoricalPriceCents, it.Source); err != nil {
			return 0, 0, err
		}
	}
	if err := audit(ctx, tx, ws, admin, "import_draft", map[string]any{"created": created, "existing": existing}); err != nil {
		return 0, 0, err
	}
	return created, existing, tx.Commit(ctx)
}

// PreviewProspect returns the private preview data, or ErrNotProspect for
// any workspace that is not an unclaimed prospect.
func PreviewProspect(ctx context.Context, pool *pgxpool.Pool, admin string, ws int) (ProspectPreview, error) {
	p := ProspectPreview{ID: ws}
	err := pool.QueryRow(ctx, `
		SELECT w.name, COALESCE(s.pickup_address,''), COALESCE(s.public_phone,''), w.time_zone
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id
		WHERE w.id=$1 AND (w.unclaimed OR `+anyDelegation+`)`, ws).Scan(&p.Name, &p.Address, &p.Phone, &p.TimeZone)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotProspect
	}
	if err != nil {
		return p, err
	}
	rows, err := pool.Query(ctx, `
		SELECT p.name, p.category, m.source, m.historical_price_cents, p.description
		FROM prospect_menu_items m JOIN products p ON p.id=m.product_id AND p.workspace_id=m.workspace_id
		WHERE m.workspace_id=$1 AND p.status<>'archived' ORDER BY p.category, p.name`, ws)
	if err != nil {
		return p, err
	}
	p.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProspectItem, error) {
		var i ProspectItem
		err := r.Scan(&i.Name, &i.Category, &i.Source, &i.HistoricalPriceCents, &i.Description)
		return i, err
	})
	if err != nil {
		return p, err
	}
	if _, err := pool.Exec(ctx, `INSERT INTO prospect_audit (workspace_id, admin_email, action) VALUES ($1,$2,'preview')`, ws, strings.ToLower(strings.TrimSpace(admin))); err != nil {
		return p, err
	}
	return p, nil
}

// PriceNote says what is known about the price. Historical prices are
// reference only and always labelled unconfirmed.
func (i ProspectItem) PriceNote() string {
	if i.HistoricalPriceCents == nil {
		return "price unknown"
	}
	c := *i.HistoricalPriceCents
	return fmt.Sprintf("historical $%d.%02d, unconfirmed", c/100, c%100)
}

// UnclaimedProspectByName returns the newest unclaimed prospect with that
// name (case-insensitive), or 0 when there is none.
func UnclaimedProspectByName(ctx context.Context, pool *pgxpool.Pool, name string) (int, error) {
	var id int
	err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE unclaimed AND lower(name)=lower($1) ORDER BY id DESC LIMIT 1`, strings.TrimSpace(name)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}
