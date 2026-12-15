package advice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/aum/memory"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors the loaders return.
var (
	ErrDenied   = errors.New("advice: not allowed")
	ErrNotFound = errors.New("advice: not found")
	ErrInvalid  = errors.New("advice: invalid")
)

// Window sizes for recommendations, in days.
const (
	DefaultDays = 30
	MinDays     = 7
	MaxDays     = 90
)

// PG reads one business's records and memory and keeps its outcome
// ledger. Every statement is scoped by the actor's workspace, and the
// actor's membership and role are read from the database on each call.
type PG struct {
	Pool   *pgxpool.Pool
	Memory *memory.Store
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// manager checks that the actor is an owner or admin of their workspace,
// as for profit figures elsewhere in the app. lock holds the membership row
// until the transaction ends.
func manager(ctx context.Context, q querier, a memory.Actor, lock bool) error {
	if a.WorkspaceID <= 0 || a.UserID <= 0 {
		return ErrDenied
	}
	sql := `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`
	if lock {
		sql += ` FOR SHARE`
	}
	var role string
	err := q.QueryRow(ctx, sql, a.WorkspaceID, a.UserID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && role != "owner" && role != "admin") {
		return ErrDenied
	}
	return err
}

func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func iso(t time.Time) string { return t.Format("2006-01-02") }

// Recommend reads the business's records for the last days days up to and
// including today, with its saved goal and decisions, and applies the
// rules. Owners and admins only: it shows costs and margins.
func (p *PG) Recommend(ctx context.Context, a memory.Actor, days int, today, now time.Time) (Result, error) {
	if days == 0 {
		days = DefaultDays
	}
	if days < MinDays || days > MaxDays {
		return Result{}, fmt.Errorf("%w: days must be %d to %d", ErrInvalid, MinDays, MaxDays)
	}
	if err := manager(ctx, p.Pool, a, false); err != nil {
		return Result{}, err
	}
	to := dateOf(today)
	in := Input{From: to.AddDate(0, 0, -(days - 1)), To: to, Days: days}

	// One snapshot, so the products, returns and counts agree.
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, ProductWindowsSQL, a.WorkspaceID, iso(in.From), iso(in.To), iso(to))
	if err != nil {
		return Result{}, fmt.Errorf("product windows: %w", err)
	}
	for rows.Next() {
		var w ProductWindow
		if err := rows.Scan(&w.ProductID, &w.SKU, &w.Name, &w.Lines, &w.LinesMissingCost, &w.Units,
			&w.RevenueCents, &w.KnownCostCents, &w.StockUnits, &w.ReorderLevel, &w.CatalogUnitCostCents, &w.AgeDays); err != nil {
			rows.Close()
			return Result{}, fmt.Errorf("scan product window: %w", err)
		}
		in.Products = append(in.Products, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Result{}, fmt.Errorf("product windows: %w", err)
	}
	if err := tx.QueryRow(ctx, ReversedOrdersSQL, a.WorkspaceID, iso(in.From), iso(in.To)).Scan(&in.ReversedOrders); err != nil {
		return Result{}, fmt.Errorf("returned orders: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}

	// Saved memory: the business's goal and the decisions about products.
	goal, ok, err := p.Memory.Objective(ctx, a, memory.MetricTargetMarginBps, now)
	if err != nil {
		return Result{}, err
	}
	if ok {
		v := goal.MetricValue
		in.TargetMarginBps, in.TargetMemoryID, in.TargetBasis = &v, goal.ID, Basis(goal.Basis)
	}
	saved, err := p.Memory.Retrieve(ctx, a, memory.MaxRetrieve, now)
	if err != nil {
		return Result{}, err
	}
	for _, m := range saved {
		// Only the business's shared decisions about a product; the
		// product itself is matched against this workspace's own catalog.
		if m.Kind == memory.KindDecision && !m.Private() && m.ProductID() > 0 {
			in.Decisions = append(in.Decisions, Decision{MemoryID: m.ID, ProductID: m.ProductID(), Text: m.Content, On: m.CreatedAt})
		}
	}
	return Recommend(in)
}

// Watch is one ledger row: a decision about a product and what the records
// show happened after it.
type Watch struct {
	ID           int64      `json:"id"`
	MemoryID     int64      `json:"memory_id"`
	ProductID    int64      `json:"product_id"`
	DecisionDate string     `json:"decision_date"`
	Outcome      Outcome    `json:"outcome"`
	CreatedAt    time.Time  `json:"created_at"`
	MeasuredAt   *time.Time `json:"measured_at,omitempty"`
}

const watchColumns = `id, memory_id, product_id, decision_date, window_days, status, reason,
	baseline_profit_cents, after_profit_cents, change_cents, COALESCE(baseline_units, 0), COALESCE(after_units, 0),
	created_at, measured_at`

func scanWatch(row pgx.Row) (Watch, error) {
	var w Watch
	var day time.Time
	var days int
	var o Outcome
	err := row.Scan(&w.ID, &w.MemoryID, &w.ProductID, &day, &days, &o.Status, &o.Reason,
		&o.BaselineProfitCents, &o.AfterProfitCents, &o.ChangeCents, &o.BaselineUnits, &o.AfterUnits,
		&w.CreatedAt, &w.MeasuredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Watch{}, ErrNotFound
	}
	o.ProfitBasis, o.Days, o.Caveats = ProfitBasis, days, outcomeCaveats
	w.DecisionDate, w.Outcome = iso(day), o
	return w, err
}

// NewWatch starts tracking what happens to a product after a decision the
// business saved. The decision memory must be an active decision shared
// with the business, and the product must be in the workspace. Watching
// the same decision and product again returns the existing row.
func (p *PG) NewWatch(ctx context.Context, a memory.Actor, memoryID, productID int64, decision time.Time, days int, today time.Time) (Watch, error) {
	if _, _, _, _, err := Windows(decision, days); err != nil {
		return Watch{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	day, now := dateOf(decision), dateOf(today)
	if day.After(now) || day.Before(now.AddDate(-1, 0, 0)) {
		return Watch{}, fmt.Errorf("%w: the decision date must be within the last year and not in the future", ErrInvalid)
	}
	if err := manager(ctx, p.Pool, a, false); err != nil {
		return Watch{}, err
	}
	m, err := p.Memory.Get(ctx, a, memoryID)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return Watch{}, ErrNotFound
		}
		return Watch{}, err
	}
	if m.Kind != memory.KindDecision || m.Status != memory.StatusActive || m.Private() {
		return Watch{}, fmt.Errorf("%w: only an active decision shared with the business can be tracked", ErrInvalid)
	}
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return Watch{}, err
	}
	defer tx.Rollback(ctx)
	if err := manager(ctx, tx, a, true); err != nil {
		return Watch{}, err
	}
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM products WHERE id = $1 AND workspace_id = $2`, productID, a.WorkspaceID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Watch{}, ErrNotFound
		}
		return Watch{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO aum_outcomes (workspace_id, memory_id, product_id, decision_date, window_days, created_by)
		VALUES ($1, $2, $3, $4::date, $5, $6) ON CONFLICT (memory_id, product_id) DO NOTHING`,
		a.WorkspaceID, memoryID, productID, iso(day), days, a.UserID); err != nil {
		return Watch{}, err
	}
	w, err := scanWatch(tx.QueryRow(ctx, `SELECT `+watchColumns+` FROM aum_outcomes
		WHERE workspace_id = $1 AND memory_id = $2 AND product_id = $3`, a.WorkspaceID, memoryID, productID))
	if err != nil {
		return Watch{}, err
	}
	if w.Outcome.Status == OutcomePending {
		w.Outcome.Reason = "Measuring has not finished."
	}
	return w, tx.Commit(ctx)
}

// Watches lists the ledger, newest first. Owners and admins only.
func (p *PG) Watches(ctx context.Context, a memory.Actor) ([]Watch, error) {
	if err := manager(ctx, p.Pool, a, false); err != nil {
		return nil, err
	}
	rows, err := p.Pool.Query(ctx, `SELECT `+watchColumns+` FROM aum_outcomes WHERE workspace_id = $1
		ORDER BY created_at DESC, id DESC LIMIT 50`, a.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Watch
	for rows.Next() {
		w, err := scanWatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// totals reads one product's sales over one window.
func totals(ctx context.Context, q querier, ws int, product int64, from, to time.Time) (Totals, error) {
	var t Totals
	err := q.QueryRow(ctx, ProductTotalsSQL, ws, product, iso(from), iso(to)).Scan(
		&t.Lines, &t.LinesMissingCost, &t.Units, &t.RevenueCents, &t.KnownCostCents)
	return t, err
}

// Measure fills in a ledger row from the business's own orders. Until the
// window after the decision has ended it changes nothing and says the row
// is pending. Once it has, the row becomes measured, with figures, or
// unverifiable, with the reason and no figures. Either is final.
func (p *PG) Measure(ctx context.Context, a memory.Actor, id int64, today, now time.Time) (Watch, error) {
	if err := manager(ctx, p.Pool, a, false); err != nil {
		return Watch{}, err
	}
	w, err := scanWatch(p.Pool.QueryRow(ctx, `SELECT `+watchColumns+` FROM aum_outcomes WHERE workspace_id = $1 AND id = $2`, a.WorkspaceID, id))
	if err != nil {
		return Watch{}, err
	}
	if w.Outcome.Status != OutcomePending {
		return w, nil
	}
	decision, err := time.Parse("2006-01-02", w.DecisionDate)
	if err != nil {
		return Watch{}, err
	}
	bf, bt, af, at, err := Windows(decision, w.Outcome.Days)
	if err != nil {
		return Watch{}, err
	}
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return Watch{}, err
	}
	defer tx.Rollback(ctx)
	if err := manager(ctx, tx, a, true); err != nil {
		return Watch{}, err
	}
	before, err := totals(ctx, tx, a.WorkspaceID, w.ProductID, bf, bt)
	if err != nil {
		return Watch{}, fmt.Errorf("baseline window: %w", err)
	}
	after, err := totals(ctx, tx, a.WorkspaceID, w.ProductID, af, at)
	if err != nil {
		return Watch{}, fmt.Errorf("after window: %w", err)
	}
	o, err := Measure(decision, w.Outcome.Days, today, before, after)
	if err != nil {
		return Watch{}, err
	}
	if o.Status == OutcomePending {
		w.Outcome = o
		return w, nil
	}
	upd, err := scanWatch(tx.QueryRow(ctx, `UPDATE aum_outcomes SET status = $3, reason = $4,
			baseline_profit_cents = $5, after_profit_cents = $6, change_cents = $7,
			baseline_units = $8, after_units = $9, measured_at = $10
		WHERE workspace_id = $1 AND id = $2 AND status = 'pending' RETURNING `+watchColumns,
		a.WorkspaceID, id, o.Status, o.Reason, o.BaselineProfitCents, o.AfterProfitCents, o.ChangeCents,
		o.BaselineUnits, o.AfterUnits, now))
	if errors.Is(err, ErrNotFound) {
		// Another request finished it first; return what it recorded.
		if err := tx.Commit(ctx); err != nil {
			return Watch{}, err
		}
		return scanWatch(p.Pool.QueryRow(ctx, `SELECT `+watchColumns+` FROM aum_outcomes WHERE workspace_id = $1 AND id = $2`, a.WorkspaceID, id))
	}
	if err != nil {
		return Watch{}, err
	}
	return upd, tx.Commit(ctx)
}
