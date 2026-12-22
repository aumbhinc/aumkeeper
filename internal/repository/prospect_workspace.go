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
	id, _, err := CreateOrFindProspect(ctx, pool, admin, in)
	return id, err
}

// CreateOrFindProspect makes the unclaimed workspace for a business typed in
// by hand, unless that business and location already has one: then it
// returns that one, with reused true, and changes nothing. It refuses a
// business that has been claimed, and a name and address that already
// match more than one workspace.
func CreateOrFindProspect(ctx context.Context, pool *pgxpool.Pool, admin string, in ProspectInput) (id int, reused bool, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	key := prospectimport.IdentityOf(in.Name, in.Address)
	// Same lock as preparing from a draft, so a business typed in by hand
	// and the same business prepared at that moment never become two.
	if err := lockProspectIdentity(ctx, tx, key); err != nil {
		return 0, false, err
	}
	found, open, err := findProspectTx(ctx, tx, key, in.Name)
	switch {
	case err != nil:
		return 0, false, err
	case found > 0 && !open:
		return 0, false, ErrProspectClaimed
	case found > 0:
		// Commit: a legacy row found here has just been given its
		// identity, and that must last.
		return found, true, tx.Commit(ctx)
	}
	if id, err = createProspectTx(ctx, tx, admin, in, key); err != nil {
		return 0, false, err
	}
	return id, false, tx.Commit(ctx)
}

// createProspectTx inserts the unclaimed workspace, its hidden storefront
// and the audit row. key is the draft identity, or "" for a business typed
// in by hand.
func createProspectTx(ctx context.Context, tx pgx.Tx, admin string, in ProspectInput, key string) (int, error) {
	in.Name, in.Address = strings.TrimSpace(in.Name), strings.TrimSpace(in.Address)
	in.Phone, in.TimeZone, in.Category = strings.TrimSpace(in.Phone), strings.TrimSpace(in.TimeZone), strings.TrimSpace(in.Category)
	if in.Name == "" || len(in.Name) > 120 || in.Address == "" || len(in.Address) > 320 || len(in.Phone) > 40 {
		return 0, errors.New("name and address required; fields too long")
	}
	var id int
	if err := tx.QueryRow(ctx, `
		INSERT INTO workspaces (name, industry, time_zone, unclaimed, created_by, prospect_key)
		VALUES ($1,$2,$3,true,NULL,NULLIF($4,'')) RETURNING id`, in.Name, in.Category, in.TimeZone, key).Scan(&id); err != nil {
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
	return id, nil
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
	if created, existing, err = importDraftTx(ctx, tx, admin, ws, d); err != nil {
		return 0, 0, err
	}
	return created, existing, tx.Commit(ctx)
}

// importDraftTx adds the draft's missing items to a workspace the caller has
// already locked and checked. It writes one audit row.
func importDraftTx(ctx context.Context, tx pgx.Tx, admin string, ws int, d prospectimport.Draft) (created, existing int, err error) {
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
	return created, existing, nil
}

// ErrProspectClaimed means the draft's business was prepared before and has
// since been claimed by its owner, so it is not prepared again.
var ErrProspectClaimed = errors.New("this business has been claimed by its owner")

// ErrAmbiguousProspect means more than one business already matches the
// draft's name and address, so an admin must load it into the right one.
var ErrAmbiguousProspect = errors.New("more than one business matches this name and address")

func lockProspectIdentity(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('prospect:' || $1, 0))`, key)
	return err
}

// findProspectTx finds the one workspace for this business and location,
// under the caller's identity lock: the one holding the key, or else one
// without a stored key whose current name and address have that identity
// (typed in before keys existed, or an owner's business). It returns 0 when
// there is none, ErrAmbiguousProspect when several match, and whether the
// one found is still unclaimed. The match is locked; unrelated rows never
// are.
func findProspectTx(ctx context.Context, tx pgx.Tx, key, name string) (id int, unclaimed bool, err error) {
	err = tx.QueryRow(ctx, `SELECT id, unclaimed FROM workspaces WHERE prospect_key=$1 FOR UPDATE`, key).Scan(&id, &unclaimed)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, unclaimed, err
	}
	// Narrow without locking: the ASCII token is in every name with this
	// identity; with none (a name in another script) every unkeyed row is
	// read, but still none is locked.
	rows, err := tx.Query(ctx, `
		SELECT w.id, w.name, COALESCE(s.pickup_address,'')
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id
		WHERE w.prospect_key IS NULL AND position($1 in lower(w.name)) > 0`, prospectimport.NameToken(name))
	if err != nil {
		return 0, false, err
	}
	var ids []int
	for rows.Next() {
		var cid int
		var n, a string
		if err := rows.Scan(&cid, &n, &a); err != nil {
			rows.Close()
			return 0, false, err
		}
		if prospectimport.IdentityOf(n, a) == key {
			ids = append(ids, cid)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	if len(ids) == 0 {
		return 0, false, nil
	}
	// Lock only the matches, then check them again as they are now.
	rows, err = tx.Query(ctx, `
		SELECT w.id, w.unclaimed, w.name, COALESCE(s.pickup_address,''), w.prospect_key IS NULL
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id
		WHERE w.id = ANY($1) ORDER BY w.id FOR UPDATE OF w`, ids)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	matches := 0
	for rows.Next() {
		var cid int
		var open, unkeyed bool
		var n, a string
		if err := rows.Scan(&cid, &open, &n, &a, &unkeyed); err != nil {
			return 0, false, err
		}
		if unkeyed && prospectimport.IdentityOf(n, a) == key {
			matches++
			id, unclaimed = cid, open
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	switch {
	case matches > 1:
		return 0, false, ErrAmbiguousProspect
	case matches == 0:
		return 0, false, nil
	}
	// It now carries the identity, so the next search finds it by key.
	if _, err := tx.Exec(ctx, `UPDATE workspaces SET prospect_key=$2 WHERE id=$1`, id, key); err != nil {
		return 0, false, err
	}
	return id, unclaimed, nil
}

// ErrDraftMismatch means a draft describes another business or location
// than the workspace it was loaded into.
var ErrDraftMismatch = errors.New("the draft describes another business or location")

// Prepared says what PrepareProspect did.
type Prepared struct {
	ID                int
	Created, Existing int
	// Resumed is true when the business had already been prepared: the
	// draft's missing items were added to that workspace, and nothing
	// else changed.
	Resumed bool
}

// PrepareProspect creates the private workspace for a reviewed draft and
// loads its items, all in one transaction: an interruption leaves nothing
// half made. The draft's identity (business and location) finds the same
// workspace every time, so a retry, a second admin at the same moment, or a
// workspace left incomplete by an older release all end in one workspace
// holding every item. Another location with the same name is another
// workspace.
func PrepareProspect(ctx context.Context, pool *pgxpool.Pool, admin string, d prospectimport.Draft) (Prepared, error) {
	if err := d.Validate(); err != nil {
		return Prepared{}, err
	}
	key := d.Identity()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Prepared{}, err
	}
	defer tx.Rollback(ctx)
	// Two admins preparing the same business, or one typing it in by hand,
	// wait for each other here; the second then finds the first one's
	// workspace.
	if err := lockProspectIdentity(ctx, tx, key); err != nil {
		return Prepared{}, err
	}
	var out Prepared
	found, open, err := findProspectTx(ctx, tx, key, d.Name)
	switch {
	case err != nil:
		return Prepared{}, err
	case found > 0 && !open:
		return Prepared{}, ErrProspectClaimed
	case found > 0:
		out.ID, out.Resumed = found, true
	default:
		if out.ID, err = createProspectTx(ctx, tx, admin, ProspectInput{
			Name: d.Name, Address: d.Address, Phone: d.Phone, TimeZone: d.TimeZone, Category: d.Category}, key); err != nil {
			return Prepared{}, err
		}
	}
	if out.Created, out.Existing, err = importDraftTx(ctx, tx, admin, out.ID, d); err != nil {
		return Prepared{}, err
	}
	return out, tx.Commit(ctx)
}

// ImportMatchingDraft loads a draft into an existing prospect only if the
// draft describes that same business and location: the workspace's stored
// identity, or, for a business first typed in by hand, its current name and
// address. A hand-typed business that matches takes the draft's identity, so
// later preparations find it.
func ImportMatchingDraft(ctx context.Context, pool *pgxpool.Pool, admin string, ws int, d prospectimport.Draft) (created, existing int, err error) {
	if err := d.Validate(); err != nil {
		return 0, 0, err
	}
	key := d.Identity()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockProspectIdentity(ctx, tx, key); err != nil {
		return 0, 0, err
	}
	var unclaimed bool
	var stored *string
	var name, address string
	err = tx.QueryRow(ctx, `
		SELECT w.unclaimed, w.prospect_key, w.name, COALESCE(s.pickup_address,'')
		FROM workspaces w LEFT JOIN storefronts s ON s.workspace_id=w.id
		WHERE w.id=$1 FOR UPDATE OF w`, ws).Scan(&unclaimed, &stored, &name, &address)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !unclaimed) {
		return 0, 0, ErrNotProspect
	}
	if err != nil {
		return 0, 0, err
	}
	switch {
	case stored != nil && *stored != key:
		return 0, 0, ErrDraftMismatch
	case stored == nil && prospectimport.IdentityOf(name, address) != key:
		return 0, 0, ErrDraftMismatch
	case stored == nil:
		var other int
		err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE prospect_key=$1`, key).Scan(&other)
		if err == nil {
			// The same business was already prepared from a draft.
			return 0, 0, ErrDraftMismatch
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET prospect_key=$2 WHERE id=$1`, ws, key); err != nil {
			return 0, 0, err
		}
	}
	if created, existing, err = importDraftTx(ctx, tx, admin, ws, d); err != nil {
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
