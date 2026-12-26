package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// BulkPriceRepository changes many prices at once (#1712). A change is kept
// in bulk_edits like any bulk edit (#1708), under a kind of its own: it is
// worked out product by product, so the owner checks the very prices that
// are saved. A product that is left out has the reason in after_value.
//
// Only the chosen price of the product itself is written. Orders, invoices
// and pack prices keep theirs. Every method takes the signed-in workspace.
type BulkPriceRepository struct{ repos *Repositories }

func NewBulkPriceRepository(r *Repositories) *BulkPriceRepository {
	return &BulkPriceRepository{repos: r}
}

// bulkPriceKind is bulk_edits.kind. It is not in BulkKinds, so the page for
// other bulk edits can't open or apply a price change.
var bulkPriceKind = BulkKind{Key: "prices", One: "price", Many: "prices"}

// ErrPricesBelowCost means the change was not made: Count new prices are
// below what the product costs, and the owner has not agreed to that many.
type ErrPricesBelowCost struct{ Count int }

func (e *ErrPricesBelowCost) Error() string {
	return fmt.Sprintf("%d prices are below cost", e.Count)
}

func priceColumn(price string) (string, bool) {
	c, ok := map[string]string{domain.PriceShelf: "price", domain.PriceOnline: "online_price", domain.PriceWholesale: "wholesale_price"}[price]
	return c, ok
}

// PriceFilter narrows the products to choose from.
type PriceFilter struct {
	Search   string // in the name, brand, SKU or barcode
	Category string // exactly this category; "" for all
	Under    int64  // only a margin below this, in hundredths of a percent; 0 for all
}

// PriceRow is a product with the price that could change, in cents.
type PriceRow struct {
	ID                 int64
	Name, SKU          string
	Price, Shelf, Cost int64
	Tax                domain.SaleTax
}

// ErrPricesAllMoved means nothing was undone: no price is still the one the
// change set.
var ErrPricesAllMoved = errors.New("every price has changed since")

// livePrice is which products can have a price changed.
const livePrice = `p.status <> 'archived'`

// priceRowsSQL reads the products that have the price. An online or wholesale
// price nobody has set is never made up here, and an online price of 0 is
// not set either: the store shows "Price on request" for it.
func priceRowsSQL(column string) string {
	set := ""
	if column != "price" {
		set = " AND p." + column + " > 0"
	}
	return `SELECT p.id, p.name, p.sku, round(COALESCE(p.` + column + `, 0) * 100)::bigint, round(p.price * 100)::bigint, round(p.cost * 100)::bigint,
		c.kind, c.rate::float8
		FROM products p LEFT JOIN tax_categories c ON c.workspace_id = p.workspace_id AND c.id = p.tax_category_id
		WHERE p.workspace_id = $1 AND ` + livePrice + set
}

func scanPriceRows(rows pgx.Rows, tax domain.SaleTax) ([]PriceRow, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PriceRow, error) {
		var p PriceRow
		var kind *string
		var rate *float64
		err := row.Scan(&p.ID, &p.Name, &p.SKU, &p.Price, &p.Shelf, &p.Cost, &kind, &rate)
		p.Tax = tax
		if kind != nil && rate != nil {
			p.Tax = tax.At(&domain.LineTax{Kind: *kind, Rate: *rate})
		}
		return p, err
	})
}

// Rows are the products that match, by name. tax is how the business taxes
// its sales. With ids not nil it is those of them that belong to the
// business, whatever by says.
func (r *BulkPriceRepository) Rows(ctx context.Context, ws int, price string, by PriceFilter, ids []int64, tax domain.SaleTax) ([]PriceRow, error) {
	return priceRows(ctx, r.repos.DB, ws, price, by, ids, tax)
}

func priceRows(ctx context.Context, q db, ws int, price string, by PriceFilter, ids []int64, tax domain.SaleTax) ([]PriceRow, error) {
	column, ok := priceColumn(price)
	if !ok {
		return nil, domain.BulkInputError("Choose which price to change.")
	}
	sql, args := priceRowsSQL(column), []any{ws}
	if ids != nil {
		by = PriceFilter{}
		args = append(args, ids)
		sql += " AND p.id = ANY($2::bigint[])"
	}
	if by.Category != "" {
		args = append(args, by.Category)
		sql += fmt.Sprintf(" AND p.category = $%d", len(args))
	}
	if s := strings.TrimSpace(by.Search); s != "" {
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)+"%", s)
		sql += fmt.Sprintf(` AND (p.name ILIKE $%[1]d OR p.brand ILIKE $%[1]d OR p.sku ILIKE $%[1]d
			OR EXISTS (SELECT 1 FROM product_codes k WHERE k.workspace_id = p.workspace_id AND k.product_id = p.id AND k.code = $%[2]d))`, len(args)-1, len(args))
	}
	rows, err := q.Query(ctx, sql+" ORDER BY lower(p.name), p.id", args...)
	if err != nil {
		return nil, fmt.Errorf("read prices: %w", err)
	}
	out, err := scanPriceRows(rows, tax)
	if err != nil {
		return nil, fmt.Errorf("read prices: %w", err)
	}
	if by.Under > 0 {
		kept := out[:0]
		for _, p := range out {
			if m, ok := domain.PriceMargin(p.Price, p.Cost, p.Tax); ok && m < by.Under {
				kept = append(kept, p)
			}
		}
		out = kept
	}
	return out, nil
}

// Categories are the categories in use, for the filter.
func (r *BulkPriceRepository) Categories(ctx context.Context, ws int) ([]string, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT DISTINCT category FROM products p WHERE workspace_id = $1 AND category <> '' AND `+livePrice+` ORDER BY 1`, ws)
	if err != nil {
		return nil, fmt.Errorf("price categories: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Prepare works out every new price and keeps it for the owner to check. No
// product changes. With ids nil it takes every product that matches by.
func (r *BulkPriceRepository) Prepare(ctx context.Context, ws int, change domain.PriceChange, by PriceFilter, ids []int64, tax domain.SaleTax, user domain.User) (int64, error) {
	if err := change.Check(); err != nil {
		return 0, err
	}
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := requireManager(ctx, tx, ws, user.ID); err != nil {
		return 0, err
	}
	products, err := priceRows(ctx, tx, ws, change.Price, by, ids, tax)
	if err != nil {
		return 0, err
	}
	switch {
	case len(products) == 0:
		return 0, domain.BulkInputError("Choose at least one product.")
	case len(products) > domain.BulkEditMax:
		return 0, domain.BulkInputError(fmt.Sprintf("That is more than %d products. Choose a category or search for some of them, and change those first.", domain.BulkEditMax))
	}
	var lines [][]any
	leftOut := 0
	for _, p := range products {
		after, left := change.After(p.Price, p.Shelf, p.Cost, p.Tax)
		switch {
		case left != "":
			leftOut++
			lines = append(lines, []any{p.ID, strconv.FormatInt(p.Price, 10), left, domain.BulkChangeLeft})
		case after != p.Price:
			lines = append(lines, []any{p.ID, strconv.FormatInt(p.Price, 10), strconv.FormatInt(after, 10), domain.BulkChangePrepared})
		}
	}
	// Changes nobody applied are of no use after a day.
	if _, err := tx.Exec(ctx, `DELETE FROM bulk_edits WHERE workspace_id = $1 AND status = 'prepared' AND created_at < $2`,
		ws, time.Now().Add(-domain.BulkEditFor)); err != nil {
		return 0, fmt.Errorf("drop old price changes: %w", err)
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO bulk_edits (workspace_id, kind, field, action, new_value, selected, too_long, user_id, user_email)
		VALUES ($1, $2, $3, 'set', $4, $5, $6, $7, $8) RETURNING id`,
		ws, bulkPriceKind.Key, change.Price, change.Code(), len(products), leftOut, nullIfZero(user.ID), user.Email).Scan(&id); err != nil {
		return 0, fmt.Errorf("save price change: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"bulk_edit_changes"},
		[]string{"bulk_edit_id", "workspace_id", "record_id", "before_value", "after_value", "state"},
		pgx.CopyFromSlice(len(lines), func(i int) ([]any, error) {
			l := lines[i]
			return []any{id, int64(ws), l[0], l[1], l[2], l[3]}, nil
		})); err != nil {
		return 0, fmt.Errorf("save new prices: %w", err)
	}
	return id, tx.Commit(ctx)
}

// BulkPriceEdit is one change with every product in it, those to look at
// first at the top.
type BulkPriceEdit struct {
	domain.BulkEdit
	Prices domain.PriceChange
	Lines  []domain.PriceChangeLine
	Online int // shelf prices whose product is online at another price
	// Wholesale counts new shelf prices below the product's wholesale price.
	Wholesale int
}

// BelowCost are the products that would be saved below their cost.
func (e BulkPriceEdit) BelowCost() (ids []int64) {
	for _, l := range e.Lines {
		if l.State == domain.BulkChangePrepared && l.BelowCost() {
			ids = append(ids, l.ProductID)
		}
	}
	return ids
}

// Get reads one change, or ErrNotFound. Costs and names are those of now.
func (r *BulkPriceRepository) Get(ctx context.Context, ws int, id int64, tax domain.SaleTax) (BulkPriceEdit, error) {
	var e BulkPriceEdit
	var err error
	e.BulkEdit, err = scanBulkEdit(r.repos.DB.QueryRow(ctx, `SELECT `+bulkEditColumns+bulkEditFrom+
		`WHERE e.workspace_id = $1 AND e.kind = $2 AND e.id = $3`, ws, bulkPriceKind.Key, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, fmt.Errorf("read price change: %w", err)
	}
	var ok bool
	if e.Prices, ok = domain.PriceChangeOf(e.Field, e.Change.Value); !ok {
		return e, ErrNotFound
	}
	column, ok := priceColumn(e.Field)
	if !ok {
		return e, ErrNotFound
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT x.record_id, COALESCE(p.name, ''), COALESCE(p.sku, ''), x.before_value, x.after_value, x.state,
		       COALESCE(round(p.cost * 100), 0)::bigint, c.kind, c.rate::float8,
		       COALESCE(p.online_published, FALSE), COALESCE(round(p.online_price * 100), 0)::bigint,
		       COALESCE(round(p.wholesale_price * 100), 0)::bigint,
		       COALESCE(round(p.`+column+` * 100), -1)::bigint, COALESCE(`+livePrice+`, FALSE)
		FROM bulk_edit_changes x
		LEFT JOIN products p ON p.workspace_id = x.workspace_id AND p.id = x.record_id
		LEFT JOIN tax_categories c ON c.workspace_id = p.workspace_id AND c.id = p.tax_category_id
		WHERE x.workspace_id = $1 AND x.bulk_edit_id = $2`, ws, id)
	if err != nil {
		return e, fmt.Errorf("read new prices: %w", err)
	}
	e.Lines, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.PriceChangeLine, error) {
		var l domain.PriceChangeLine
		var before, after string
		var kind *string
		var rate *float64
		var published, live bool
		var online, wholesale, now int64
		if err := row.Scan(&l.ProductID, &l.Name, &l.SKU, &before, &after, &l.State, &l.Cost, &kind, &rate, &published, &online, &wholesale, &now, &live); err != nil {
			return l, err
		}
		l.Tax = tax
		if kind != nil && rate != nil {
			l.Tax = tax.At(&domain.LineTax{Kind: *kind, Rate: *rate})
		}
		l.Before, l.After, l.Left = priceValues(before, after)
		l.Moved = l.Left == "" && l.State == domain.BulkChangePrepared && (!live || now != l.Before)
		if e.Field == domain.PriceShelf && l.Left == "" && !l.Moved && (l.State == domain.BulkChangePrepared || l.State == domain.BulkChangeApplied) {
			if published && online > 0 && online != l.After {
				e.Online++
			}
			if wholesale > l.After {
				e.Wholesale++
			}
		}
		return l, nil
	})
	if err != nil {
		return e, fmt.Errorf("read new prices: %w", err)
	}
	domain.SortPriceChanges(e.Lines)
	return e, nil
}

// priceValues reads a line's two values. An after that is no number is the
// reason the product is left out.
func priceValues(before, after string) (was, now int64, left string) {
	was, _ = strconv.ParseInt(before, 10, 64)
	now, err := strconv.ParseInt(after, 10, 64)
	if err != nil {
		return was, 0, after
	}
	return was, now, ""
}

// Recent returns the latest changes that were made.
func (r *BulkPriceRepository) Recent(ctx context.Context, ws, limit int) ([]domain.BulkEdit, error) {
	return NewBulkEditRepository(r.repos).Recent(ctx, ws, bulkPriceKind, limit)
}

// Apply saves the prices of a prepared change. A product whose price is no
// longer the one the owner was shown is left alone, and applying again
// changes nothing. agreed is PricesAgreed of the products the owner accepts
// below cost; if those are not the ones now, nothing is saved and
// *ErrPricesBelowCost says how many there are.
func (r *BulkPriceRepository) Apply(ctx context.Context, ws int, id int64, agreed string, tax domain.SaleTax, cur currency.Currency, user domain.User) error {
	return r.write(ctx, ws, id, agreed, tax, cur, user, false)
}

// Undo puts the old prices back, except where a price has changed since. If
// that is all of them it is ErrPricesAllMoved, and the change can still be
// undone once a newer one has been.
func (r *BulkPriceRepository) Undo(ctx context.Context, ws int, id int64, cur currency.Currency, user domain.User) error {
	return r.write(ctx, ws, id, "", domain.SaleTax{}, cur, user, true)
}

func (r *BulkPriceRepository) write(ctx context.Context, ws int, id int64, agreed string, tax domain.SaleTax, cur currency.Currency, user domain.User, undo bool) error {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := requireManager(ctx, tx, ws, user.ID); err != nil {
		return err
	}
	// The workspace first, as for a sale (#544), then products in id order,
	// so this can't deadlock with one.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, ws); err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	// The row lock makes a second tap wait, and then find the work done.
	var price, status string
	var created time.Time
	err = tx.QueryRow(ctx, `SELECT field, status, created_at FROM bulk_edits WHERE workspace_id = $1 AND kind = $2 AND id = $3 FOR UPDATE`,
		ws, bulkPriceKind.Key, id).Scan(&price, &status, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock price change: %w", err)
	}
	column, ok := priceColumn(price)
	if !ok {
		return ErrNotFound
	}
	switch {
	case undo && status == domain.BulkUndone, !undo && status != domain.BulkPrepared:
		return nil
	case undo && status != domain.BulkApplied:
		return domain.ErrBulkNotReady
	case !undo && time.Since(created) > domain.BulkEditFor:
		return domain.ErrBulkExpired
	}
	from, done, left := domain.BulkChangePrepared, domain.BulkChangeApplied, domain.BulkChangeLeft
	if undo {
		from, done, left = domain.BulkChangeApplied, domain.BulkChangeUndone, domain.BulkChangeUndoLeft
	}
	type move struct{ was, now int64 }
	moves := map[int64]move{}
	ids := []int64{} // never nil, which would mean every product
	rows, err := tx.Query(ctx, `SELECT record_id, before_value, after_value FROM bulk_edit_changes WHERE bulk_edit_id = $1 AND workspace_id = $2 AND state = $3`, id, ws, from)
	if err != nil {
		return fmt.Errorf("read new prices: %w", err)
	}
	ids, err = pgx.AppendRows(ids, rows, func(row pgx.CollectableRow) (int64, error) {
		var product int64
		var before, after string
		if err := row.Scan(&product, &before, &after); err != nil {
			return 0, err
		}
		was, now, reason := priceValues(before, after)
		if reason != "" {
			return 0, fmt.Errorf("product %d has no new price", product)
		}
		if undo {
			was, now = now, was
		}
		moves[product] = move{was, now}
		return product, nil
	})
	if err != nil {
		return fmt.Errorf("read new prices: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM products WHERE workspace_id = $1 AND id = ANY($2::bigint[]) ORDER BY id FOR UPDATE`, ws, ids); err != nil {
		return fmt.Errorf("lock products: %w", err)
	}
	products, err := priceRows(ctx, tx, ws, price, PriceFilter{}, ids, tax)
	if err != nil {
		return err
	}
	var changed, cents, losing []int64
	var notes []string
	label := map[string]string{domain.PriceShelf: "Price", domain.PriceOnline: "Online price", domain.PriceWholesale: "Wholesale price"}[price]
	what := fmt.Sprintf("Change of many prices, number %d", id)
	if undo {
		what = fmt.Sprintf("Undo of the change of many prices, number %d", id)
	}
	for _, p := range products {
		m, ok := moves[p.ID]
		if !ok || p.Price != m.was {
			continue
		}
		if !undo && domain.PriceBelowCost(m.now, p.Cost, p.Tax) {
			losing = append(losing, p.ID)
		}
		changed, cents = append(changed, p.ID), append(cents, m.now)
		notes = append(notes, fmt.Sprintf("%s %s → %s. %s", label, cur.Cents(m.was), cur.Cents(m.now), what))
	}
	if len(losing) > 0 && domain.PricesAgreed(losing) != agreed {
		return &ErrPricesBelowCost{Count: len(losing)}
	}
	if undo && len(changed) == 0 {
		return ErrPricesAllMoved
	}
	if _, err := tx.Exec(ctx, `
		UPDATE products p SET `+column+` = x.cents::numeric / 100, updated_at = NOW()
		FROM unnest($2::bigint[], $3::bigint[]) AS x(id, cents) WHERE p.workspace_id = $1 AND p.id = x.id`, ws, changed, cents); err != nil {
		return fmt.Errorf("save prices: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email)
		SELECT $1, x.id, x.note, $4, $5 FROM unnest($2::bigint[], $3::text[]) AS x(id, note)`, ws, changed, notes, nullIfZero(user.ID), user.Email); err != nil {
		return fmt.Errorf("save price history: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE bulk_edit_changes SET state = $3 WHERE bulk_edit_id = $1 AND record_id = ANY($2::bigint[])`, id, changed, done); err != nil {
		return fmt.Errorf("mark changed prices: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE bulk_edit_changes SET state = $3 WHERE bulk_edit_id = $1 AND state = $2`, id, from, left); err != nil {
		return fmt.Errorf("mark prices left alone: %w", err)
	}
	finish, args := `UPDATE bulk_edits SET status = 'applied', applied_at = NOW() WHERE workspace_id = $1 AND id = $2`, []any{ws, id}
	if undo {
		finish, args = `UPDATE bulk_edits SET status = 'undone', undone_at = NOW(), undone_by_email = $3 WHERE workspace_id = $1 AND id = $2`, append(args, user.Email)
	}
	if _, err := tx.Exec(ctx, finish, args...); err != nil {
		return fmt.Errorf("finish price change: %w", err)
	}
	return tx.Commit(ctx)
}
