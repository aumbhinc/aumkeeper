package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Food cost & accounting (#1540): what the owner chose, and the journal each
// food purchase posts because of it.

// FoodCostRepository reads and saves a business's food cost settings.
type FoodCostRepository struct{ repos *Repositories }

func NewFoodCostRepository(r *Repositories) *FoodCostRepository { return &FoodCostRepository{repos: r} }

// ErrFoodAccount means an account the owner chose for food was archived since.
var ErrFoodAccount = errors.New("an account chosen for food is archived")

// ErrEstimateChanged means someone else changed a dish's estimate meanwhile.
var ErrEstimateChanged = errors.New("a food cost estimate was changed by someone else")

const foodMethodColumns = `SELECT m.method, m.cost_code, m.pay_code, m.accountant, m.starts_on, COALESCE(NULLIF(u.full_name, ''), u.email, ''), m.created_at
	FROM food_cost_methods m LEFT JOIN users u ON u.id = m.set_by WHERE m.workspace_id = $1`

func scanFoodMethod(row pgx.Row) (m domain.FoodCostMethod, err error) {
	err = row.Scan(&m.Method, &m.CostCode, &m.PayCode, &m.Accountant, &m.StartsOn, &m.SetBy, &m.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.FoodCostMethod{}, nil
	}
	if err != nil {
		return m, fmt.Errorf("read food cost method: %w", err)
	}
	return m, nil
}

// foodMethodOn is the choice in force on day.
func foodMethodOn(ctx context.Context, q db, ws int, day time.Time) (domain.FoodCostMethod, error) {
	return scanFoodMethod(q.QueryRow(ctx, foodMethodColumns+` AND m.starts_on <= $2 ORDER BY m.id DESC LIMIT 1`, ws, day.Format(time.DateOnly)))
}

// Methods lists the business's choices, newest first.
func (r *FoodCostRepository) Methods(ctx context.Context, ws int) (out []domain.FoodCostMethod, err error) {
	rows, err := r.repos.DB.Query(ctx, foodMethodColumns+` ORDER BY m.id DESC LIMIT 200`, ws)
	if err != nil {
		return nil, fmt.Errorf("food cost methods: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		m, err := scanFoodMethod(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMethod saves a new choice. Choosing what is already in force saves
// nothing, so a double tap leaves one record.
func (r *FoodCostRepository) SetMethod(ctx context.Context, ws, by int, m domain.FoodCostMethod) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// One choice at a time, and none while a purchase is being posted.
	if _, err := tx.Exec(ctx, foodMethodLock, ws); err != nil {
		return fmt.Errorf("lock food cost method: %w", err)
	}
	now, err := scanFoodMethod(tx.QueryRow(ctx, foodMethodColumns+` ORDER BY m.id DESC LIMIT 1`, ws))
	if err != nil {
		return err
	}
	if now.Method == m.Method && now.CostCode == m.CostCode && now.PayCode == m.PayCode && now.Accountant == m.Accountant {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO food_cost_methods (workspace_id, method, cost_code, pay_code, accountant, starts_on, set_by) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		ws, m.Method, m.CostCode, m.PayCode, m.Accountant, m.StartsOn.Format(time.DateOnly), by); err != nil {
		return fmt.Errorf("save food cost method: %w", err)
	}
	return tx.Commit(ctx)
}

const foodMethodLock = `SELECT pg_advisory_xact_lock(hashtextextended('food-cost-method', $1::bigint))`

func foodSource(id int) string         { return fmt.Sprintf("food-purchase:%d", id) }
func foodReversalSource(id int) string { return fmt.Sprintf("food-purchase-reversal:%d", id) }

// postFoodPurchase posts e, a purchase just saved in tx, by the method in
// force on its date, and reports whether it did. Without one that posts, it
// does nothing. A closed period is refused, and the caller rolls the purchase
// back with it.
func postFoodPurchase(ctx context.Context, tx pgx.Tx, e domain.LedgerEntry, by int) (bool, error) {
	if _, err := tx.Exec(ctx, foodMethodLock, e.WorkspaceID); err != nil {
		return false, fmt.Errorf("lock food cost method: %w", err)
	}
	m, err := foodMethodOn(ctx, tx, e.WorkspaceID, e.Date)
	if err != nil || m.Method != domain.FoodWhenBought {
		return false, err
	}
	pay := e.PaidFrom
	if pay == "" {
		pay = m.PayCode
	}
	var templates []accounting.AccountTemplate
	for _, code := range []string{m.CostCode, pay} {
		if code == drawerAccountTemplates[0].Code {
			templates = append(templates, drawerAccountTemplates[0])
		} else {
			templates = append(templates, starterAccounts(code)...)
		}
	}
	ids, err := resolveLedgerAccounts(ctx, tx, e.WorkspaceID, templates)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrFoodAccount
	}
	if err != nil {
		return false, err
	}
	cents := int64(math.Round(e.Amount * 100))
	_, err = accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(e.WorkspaceID), Date: e.Date, SourceKey: foodSource(e.ID), Description: "Food bought", PostedBy: int64(by),
		Lines: []accounting.Line{{AccountID: ids[m.CostCode], DebitCents: cents}, {AccountID: ids[pay], CreditCents: cents}},
	})
	return err == nil, err
}

// unpostFoodPurchase reverses what ledger entry id posted, on the same date,
// so the two cancel out in every period. Nothing posted: nothing to do.
func unpostFoodPurchase(ctx context.Context, tx pgx.Tx, ws, id, by int) error {
	var journal int64
	var day time.Time
	err := tx.QueryRow(ctx, `SELECT id, entry_date FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted`, ws, foodSource(id)).Scan(&journal, &day)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read food purchase journal: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT account_id, debit_cents, credit_cents FROM accounting_lines WHERE workspace_id = $1 AND journal_id = $2`, ws, journal)
	if err != nil {
		return fmt.Errorf("read food purchase lines: %w", err)
	}
	lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (l accounting.Line, err error) {
		err = row.Scan(&l.AccountID, &l.DebitCents, &l.CreditCents)
		return l, err
	})
	if err != nil {
		return fmt.Errorf("read food purchase lines: %w", err)
	}
	_, err = accounting.PostEntry(ctx, tx, accounting.Journal{
		WorkspaceID: int64(ws), Date: day, SourceKey: foodReversalSource(id), Description: "Food bought, deleted from the Ledger",
		PostedBy: int64(by), Reverses: journal, Lines: accounting.ReverseLines(lines),
	})
	return err
}

// Costs reads a period's food figures.
func (r *FoodCostRepository) Costs(ctx context.Context, ws int, from, to time.Time) (domain.FoodCosts, error) {
	profit, err := readProfit(ctx, r.repos.DB, ws, from, to)
	if err != nil {
		return domain.FoodCosts{}, err
	}
	return readFoodCosts(ctx, r.repos.DB, ws, from, to, profit)
}

func readFoodCosts(ctx context.Context, q db, ws int, from, to time.Time, profit ProfitSnapshot) (f domain.FoodCosts, err error) {
	f.Estimate = profit.EstimatedCostCents
	if f.Method, err = foodMethodOn(ctx, q, ws, to); err != nil {
		return f, err
	}
	// A dish's lines are those that took no stock. One order never has the
	// same product both ways: its lines are priced under one lock.
	if err = q.QueryRow(ctx, saleEventsCTE+` SELECT COALESCE(SUM(e.net_cents), 0)::bigint FROM events e
		WHERE EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = e.order_id AND i.product_id = e.product_id AND NOT i.stock_tracked)`, ws, from, to).Scan(&f.Sales); err != nil {
		return f, fmt.Errorf("dish sales: %w", err)
	}
	if err = q.QueryRow(ctx, `
		SELECT COUNT(*) FROM orders o JOIN order_items i ON i.order_id = o.id
		LEFT JOIN products p ON p.id = i.product_id AND p.workspace_id = o.workspace_id
		WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.order_date BETWEEN $2 AND $3 AND NOT i.stock_tracked AND `+lineCost+` IS NULL`,
		ws, from, to).Scan(&f.NoEstimate); err != nil {
		return f, fmt.Errorf("dishes without an estimate: %w", err)
	}
	// What was in force is judged as it was when the purchase was recorded: the
	// latest choice made by then that had begun by the purchase's date.
	if err = q.QueryRow(ctx, `
		SELECT COALESCE(SUM(e.amount * 100), 0)::bigint,
		       COUNT(*) FILTER (WHERE j.id IS NULL AND m.method = 'outside'),
		       COALESCE(SUM(e.amount * 100) FILTER (WHERE j.id IS NULL AND m.method = 'outside'), 0)::bigint,
		       COUNT(*) FILTER (WHERE j.id IS NULL AND m.method IS DISTINCT FROM 'outside'),
		       COALESCE(SUM(e.amount * 100) FILTER (WHERE j.id IS NULL AND m.method IS DISTINCT FROM 'outside'), 0)::bigint
		FROM ledger_entries e
		LEFT JOIN LATERAL (SELECT c.method FROM food_cost_methods c
			WHERE c.workspace_id = e.workspace_id AND c.starts_on <= e.entry_date AND c.created_at <= e.created_at
			ORDER BY c.id DESC LIMIT 1) m ON TRUE
		LEFT JOIN accounting_journals j ON j.workspace_id = e.workspace_id AND j.source_key = 'food-purchase:' || e.id AND j.posted
		WHERE e.workspace_id = $1 AND e.kind = 'expense' AND lower(trim(e.category)) = lower($4) AND e.entry_date BETWEEN $2 AND $3`,
		ws, from, to, domain.FoodCategory).Scan(&f.Bought, &f.Outside, &f.OutsideCents, &f.Unchosen, &f.UnchosenCents); err != nil {
		return f, fmt.Errorf("food bought: %w", err)
	}
	if err = q.QueryRow(ctx, `
		SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
		FROM accounting_journals j JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id
		JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id AND a.account_group = 5
		WHERE j.workspace_id = $1 AND j.posted AND j.entry_date BETWEEN $2 AND $3
		  AND (j.source_key LIKE 'food-purchase:%' OR j.source_key LIKE 'food-purchase-reversal:%')`, ws, from, to).Scan(&f.Posted); err != nil {
		return f, fmt.Errorf("food cost in the books: %w", err)
	}
	return f, nil
}

// Dish is a made-to-order product and the owner's estimate, in cents.
type Dish struct {
	ID            int
	Name, Variant string
	Price, Cost   int64
}

// Dishes lists the products made to order, those without an estimate first.
func (r *FoodCostRepository) Dishes(ctx context.Context, ws, limit int) ([]Dish, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT id, name, variant, (price * 100)::bigint, (cost * 100)::bigint FROM products
		WHERE workspace_id = $1 AND NOT track_stock AND status <> 'archived' ORDER BY cost > 0, lower(name), id LIMIT $2`, ws, limit)
	if err != nil {
		return nil, fmt.Errorf("dishes: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (d Dish, err error) {
		err = row.Scan(&d.ID, &d.Name, &d.Variant, &d.Price, &d.Cost)
		return d, err
	})
}

// Estimate is an owner's new estimate for a dish, and the one they saw.
type Estimate struct{ Was, Now int64 }

// SaveEstimates saves dishes' estimated food cost, all or none.
func (r *FoodCostRepository) SaveEstimates(ctx context.Context, ws int, by domain.User, changes map[int]Estimate) error {
	ids := make([]int, 0, len(changes))
	for id := range changes {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// The workspace before its products, as a sale does (#544).
	var code string
	if err := tx.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1 FOR KEY SHARE`, ws).Scan(&code); err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	cur := currency.For(code)
	for _, id := range ids {
		c := changes[id]
		var cost int64
		err := tx.QueryRow(ctx, `SELECT (cost * 100)::bigint FROM products WHERE workspace_id = $1 AND id = $2 AND NOT track_stock FOR UPDATE`, ws, id).Scan(&cost)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("lock dish: %w", err)
		case cost == c.Now: // a second tap
			continue
		case cost != c.Was:
			return ErrEstimateChanged
		}
		if _, err := tx.Exec(ctx, `UPDATE products SET cost = $3::numeric / 100, updated_at = NOW() WHERE workspace_id = $1 AND id = $2`, ws, id, c.Now); err != nil {
			return fmt.Errorf("save estimate: %w", err)
		}
		if err := logEvents(ctx, tx, ws, id, by, "Estimated food cost: "+cur.Cents(c.Was)+" → "+cur.Cents(c.Now)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
