package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Moving a business that already has prices to another currency (#1530).
// AumKeeper never converts an amount: the owner enters every price again,
// and Reprice clears each old number before the currency changes. The
// database refuses the change while any amount above zero is left, so a
// column added later and missed here stops the move instead of turning
// $25 into Rs 25.

var (
	// ErrPricesChanged means a price was added or edited after the owner
	// saw the list; they have to look at it again.
	ErrPricesChanged = errors.New("the business's prices changed since they were listed")
	// ErrPriceMissing means a product has no new price and the owner did
	// not agree to make such products drafts.
	ErrPriceMissing = errors.New("a product has no new price")
)

// Kinds of amounts an owner enters again.
const (
	RepricePrice         = "price"
	RepriceOnline        = "online"
	RepriceWholesale     = "wholesale"
	RepriceCost          = "cost"
	RepricePack          = "pack"
	RepricePackWholesale = "packwholesale"
	RepriceTier          = "tier"
	RepriceWage          = "wage"
)

// RepriceItem is one amount in the old currency.
type RepriceItem struct {
	Kind string
	ID   int // of the product, pack, quantity price or staff member
	// ProductID is the product it belongs to; 0 for a wage.
	ProductID int
	Name      string
	Detail    string // the pack's name or the quantity
	OldCents  int64
}

// Key names the item in a form.
func (i RepriceItem) Key() string { return i.Kind + "-" + strconv.Itoa(i.ID) }

// Required reports whether the product can't be sold without it. The others
// may be left out: a cost or wage then counts as not entered, and a
// wholesale or quantity price is removed.
func (i RepriceItem) Required() bool {
	return i.Kind == RepricePrice || i.Kind == RepriceOnline || i.Kind == RepricePack
}

// CurrencyBlocker is a kind of record that keeps a currency fixed.
type CurrencyBlocker struct {
	Label string
	Count int
}

// CurrencyState is what a business's currency depends on.
type CurrencyState struct {
	// HasAmounts: something above zero, so the currency can't simply change.
	HasAmounts bool
	// Blockers are records that can't be entered again. With none, Reprice
	// can move the business.
	Blockers []CurrencyBlocker
}

// currencyBlockers counts, for one business ($1), the records that fix its
// currency for good. TestCurrencyBlockersCoverTheLock compares it with the
// database's own list.
const currencyBlockers = `
	SELECT label, n FROM (VALUES
		(1, 'sales and orders', (SELECT count(*) FROM orders WHERE workspace_id = $1)),
		(2, 'parked sales', (SELECT count(*) FROM parked_sales WHERE workspace_id = $1)),
		(3, 'invoices', (SELECT count(*) FROM invoices WHERE workspace_id = $1)),
		(4, 'invoice payments', (SELECT count(*) FROM invoice_payments WHERE workspace_id = $1)),
		(5, 'income and expense entries', (SELECT count(*) FROM ledger_entries WHERE workspace_id = $1)),
		(6, 'accounting entries', (SELECT count(*) FROM accounting_journals WHERE workspace_id = $1)
			+ (SELECT count(*) FROM accounting_opening_drafts WHERE workspace_id = $1)),
		(7, 'purchase orders and bills', (SELECT count(*) FROM purchase_orders WHERE workspace_id = $1)
			+ (SELECT count(*) FROM purchase_order_bills WHERE workspace_id = $1)),
		(8, 'deliveries received', (SELECT count(*) FROM stock_receipts WHERE workspace_id = $1)),
		(9, 'pay runs', (SELECT count(*) FROM payroll_runs WHERE workspace_id = $1)),
		(10, 'cash drawer records', (SELECT count(*) FROM cash_drawer_days WHERE workspace_id = $1)
			+ (SELECT count(*) FROM cash_drawer_movements WHERE workspace_id = $1)),
		(11, 'bank and card deposits', (SELECT count(*) FROM bank_deposits WHERE workspace_id = $1)
			+ (SELECT count(*) FROM processor_settlements WHERE workspace_id = $1)),
		(12, 'price checks', (SELECT count(*) FROM pricing_checks WHERE workspace_id = $1)),
		(13, 'targets', (SELECT count(*) FROM workspace_targets WHERE workspace_id = $1)
			+ (SELECT count(*) FROM workspace_target_changes WHERE workspace_id = $1)),
		(14, 'spending limits for Aum', (SELECT count(*) FROM delegation_policies WHERE workspace_id = $1)
			+ (SELECT count(*) FROM delegation_decisions WHERE workspace_id = $1)
			+ (SELECT count(*) FROM delegation_spend WHERE workspace_id = $1)),
		(15, 'business plans', (SELECT count(*) FROM startup_plans WHERE workspace_id = $1))
	) AS b(pos, label, n) WHERE n > 0 ORDER BY pos`

// repriceItems lists every amount above zero that an owner can enter again.
// An online price equal to the shop price is not listed: it stays equal.
const repriceItems = `
	SELECT kind, id, product_id, name, detail, cents FROM (
		SELECT 1 AS pos, 'price' AS kind, p.id, p.id AS product_id, p.name, p.variant AS detail, round(p.price * 100)::bigint AS cents, 0 AS sub FROM products p WHERE p.workspace_id = $1
		UNION ALL SELECT 2, 'online', p.id, p.id, p.name, p.variant, round(p.online_price * 100)::bigint, 0 FROM products p WHERE p.workspace_id = $1 AND p.online_price <> p.price
		UNION ALL SELECT 3, 'wholesale', p.id, p.id, p.name, p.variant, round(p.wholesale_price * 100)::bigint, 0 FROM products p WHERE p.workspace_id = $1
		UNION ALL SELECT 4, 'cost', p.id, p.id, p.name, p.variant, round(p.cost * 100)::bigint, 0 FROM products p WHERE p.workspace_id = $1
		UNION ALL SELECT 5, 'pack', k.id, p.id, p.name, k.name, round(k.price * 100)::bigint, k.units FROM product_packs k JOIN products p ON p.id = k.product_id WHERE k.workspace_id = $1
		UNION ALL SELECT 6, 'packwholesale', k.id, p.id, p.name, k.name, round(k.wholesale_price * 100)::bigint, k.units FROM product_packs k JOIN products p ON p.id = k.product_id WHERE k.workspace_id = $1
		UNION ALL SELECT 7, 'tier', t.id, p.id, p.name, trim(COALESCE(k.name, '') || ' ' || t.min_qty || ' or more'), round(t.price * 100)::bigint, t.min_qty
			FROM price_tiers t JOIN products p ON p.id = t.product_id LEFT JOIN product_packs k ON k.id = t.pack_id WHERE t.workspace_id = $1
		UNION ALL SELECT 8, 'wage', s.id, 0, trim(s.first_name || ' ' || s.last_name), '', round(s.wage * 100)::bigint, 0 FROM staff s WHERE s.workspace_id = $1
	) a WHERE cents <> 0
	ORDER BY product_id = 0, lower(name), product_id, pos, sub, id`

type amountQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func currencyState(ctx context.Context, q amountQuerier, workspaceID int) (CurrencyState, error) {
	var st CurrencyState
	if err := q.QueryRow(ctx, `SELECT workspace_has_amounts($1)`, workspaceID).Scan(&st.HasAmounts); err != nil {
		return st, fmt.Errorf("check workspace amounts: %w", err)
	}
	if !st.HasAmounts {
		return st, nil
	}
	rows, err := q.Query(ctx, currencyBlockers, workspaceID)
	if err != nil {
		return st, fmt.Errorf("count workspace records: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var b CurrencyBlocker
		if err := rows.Scan(&b.Label, &b.Count); err != nil {
			return st, fmt.Errorf("count workspace records: %w", err)
		}
		st.Blockers = append(st.Blockers, b)
	}
	return st, rows.Err()
}

func listRepriceItems(ctx context.Context, q amountQuerier, workspaceID int) ([]RepriceItem, string, error) {
	rows, err := q.Query(ctx, repriceItems, workspaceID)
	if err != nil {
		return nil, "", fmt.Errorf("list prices: %w", err)
	}
	defer rows.Close()
	var out []RepriceItem
	sum := sha256.New()
	for rows.Next() {
		var i RepriceItem
		if err := rows.Scan(&i.Kind, &i.ID, &i.ProductID, &i.Name, &i.Detail, &i.OldCents); err != nil {
			return nil, "", fmt.Errorf("list prices: %w", err)
		}
		fmt.Fprintf(sum, "%s %d\n", i.Key(), i.OldCents)
		out = append(out, i)
	}
	return out, hex.EncodeToString(sum.Sum(nil)), rows.Err()
}

// CurrencyState reports whether the business's currency can change.
func (s *WorkspaceDataStore) CurrencyState(ctx context.Context, workspaceID int) (CurrencyState, error) {
	return currencyState(ctx, s.repos.DB, workspaceID)
}

// RepriceItems lists the amounts an owner has to enter again, and a version
// that changes when any of them does.
func (s *WorkspaceDataStore) RepriceItems(ctx context.Context, workspaceID int) ([]RepriceItem, string, error) {
	return listRepriceItems(ctx, s.repos.DB, workspaceID)
}

// RepriceInput is what the owner approved.
type RepriceInput struct {
	Country string
	// Version is the list the owner saw (RepriceItems).
	Version string
	// Cents holds the new amounts by RepriceItem.Key, in hundredths of the
	// new currency. One left out, or 0, was not entered.
	Cents map[string]int64
	// DraftUnpriced: products without a new price become drafts, off the
	// store and out of New sale until the owner prices them.
	DraftUnpriced bool
}

// moveCountry changes the country and currency for the business's owner
// ($1, $2). The state and all tax settings belong to the old country, so they are
// cleared, never carried over; the time zone changes only when the new
// country has just one.
const moveCountry = `
	UPDATE workspaces SET country = $3, currency = $4, state = '', sales_tax_rate = 0,
		tax_name = '', tax_number = '', prices_include_tax = FALSE,
		time_zone = CASE WHEN $5::text = '' THEN time_zone ELSE $5::text END, updated_at = NOW()
	WHERE id = $1 AND EXISTS (
		SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'
	)`

// moveCountryError turns the database's refusal into ErrCurrencyFixed.
func moveCountryError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "workspaces_currency_locked" {
		return ErrCurrencyFixed
	}
	if err != nil {
		return fmt.Errorf("set workspace country: %w", err)
	}
	return nil
}

// Reprice moves a business to another country's currency with the prices its
// owner approved. Everything happens in one transaction or not at all.
func (s *WorkspaceDataStore) Reprice(ctx context.Context, workspaceID, userID int, in RepriceInput) error {
	country, ok := currency.LookupCountry(in.Country)
	if !ok {
		return fmt.Errorf("reprice: unknown country %q", in.Country)
	}
	tx, err := s.repos.beginAudited(domain.WithAuditActor(ctx, domain.AuditActor{UserID: userID}))
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// The business first, then its products, in the order a sale locks
	// them. New records wait for this lock, and no price can change until
	// the new ones are in.
	var id int
	err = tx.QueryRow(ctx, `
		SELECT w.id FROM workspaces w WHERE w.id = $1 AND EXISTS (
			SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'
		) FOR UPDATE`, workspaceID, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("reprice: lock business: %w", err)
	}
	for _, table := range []string{"products", "product_packs", "price_tiers", "staff"} {
		if _, err := tx.Exec(ctx, `SELECT id FROM `+table+` WHERE workspace_id = $1 ORDER BY id FOR UPDATE`, workspaceID); err != nil {
			return fmt.Errorf("reprice: lock %s: %w", table, err)
		}
	}
	state, err := currencyState(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	if len(state.Blockers) > 0 {
		return ErrCurrencyFixed
	}
	items, version, err := listRepriceItems(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	if version != in.Version {
		return ErrPricesChanged
	}
	drafts := map[int]bool{}
	ids, cents := map[string][]int{}, map[string][]int64{}
	for _, item := range items {
		c := in.Cents[item.Key()]
		switch {
		case c < 0:
			return fmt.Errorf("reprice: negative amount for %s", item.Key())
		case c > 0:
			ids[item.Kind] = append(ids[item.Kind], item.ID)
			cents[item.Kind] = append(cents[item.Kind], c)
		case item.Required():
			drafts[item.ProductID] = true
		}
	}
	if len(drafts) > 0 && !in.DraftUnpriced {
		return ErrPriceMissing
	}

	run := func(what, sql string, args ...any) error {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("reprice: %s: %w", what, err)
		}
		return nil
	}
	// Products sold online at the shop price go on doing so.
	var sameOnline []int
	rows, err := tx.Query(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND online_price = price AND price <> 0`, workspaceID)
	if err != nil {
		return fmt.Errorf("reprice: online prices: %w", err)
	}
	if sameOnline, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return fmt.Errorf("reprice: online prices: %w", err)
	}

	// 1. Clear every old number.
	for _, step := range []struct{ what, sql string }{
		{"clear products", `UPDATE products SET price = 0, cost = 0, wholesale_price = NULL,
			online_price = CASE WHEN online_price IS NULL THEN NULL ELSE 0 END, updated_at = NOW() WHERE workspace_id = $1`},
		{"clear packs", `UPDATE product_packs SET price = 0, wholesale_price = NULL, updated_at = NOW() WHERE workspace_id = $1`},
		{"clear quantity prices", `UPDATE price_tiers SET price = 0 WHERE workspace_id = $1`},
		{"clear wages", `UPDATE staff SET wage = 0 WHERE workspace_id = $1 AND wage <> 0`},
		{"clear menu reference prices", `UPDATE prospect_menu_items SET historical_price_cents = NULL WHERE workspace_id = $1`},
	} {
		if err := run(step.what, step.sql, workspaceID); err != nil {
			return err
		}
	}
	// 2. Change the currency. The database checks that step 1 left nothing.
	tag, err := tx.Exec(ctx, moveCountry, workspaceID, userID, country.Code, country.Currency, currency.LocalFor(country.Code).TimeZone)
	if err := moveCountryError(err); err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	// 3. Write what the owner approved.
	for _, t := range []struct{ kind, table, column string }{
		{RepricePrice, "products", "price"}, {RepriceOnline, "products", "online_price"},
		{RepriceWholesale, "products", "wholesale_price"}, {RepriceCost, "products", "cost"},
		{RepricePack, "product_packs", "price"}, {RepricePackWholesale, "product_packs", "wholesale_price"},
		{RepriceTier, "price_tiers", "price"}, {RepriceWage, "staff", "wage"},
	} {
		if err := run("new "+t.kind, `UPDATE `+t.table+` t SET `+t.column+` = v.cents / 100.0
			FROM unnest($2::bigint[], $3::bigint[]) AS v(id, cents)
			WHERE t.workspace_id = $1 AND t.id = v.id`, workspaceID, ids[t.kind], cents[t.kind]); err != nil {
			return err
		}
	}
	if err := run("online prices", `UPDATE products SET online_price = price WHERE workspace_id = $1 AND id = ANY($2)`, workspaceID, sameOnline); err != nil {
		return err
	}
	if err := run("quantity prices left out", `DELETE FROM price_tiers WHERE workspace_id = $1 AND price = 0`, workspaceID); err != nil {
		return err
	}
	unpriced := make([]int, 0, len(drafts))
	for id := range drafts {
		unpriced = append(unpriced, id)
	}
	if err := run("drafts", `UPDATE products SET status = 'draft', online_published = FALSE WHERE workspace_id = $1 AND id = ANY($2)`, workspaceID, unpriced); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("reprice: commit: %w", err)
	}
	return nil
}
