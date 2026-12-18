package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// DailyReportRepository reads the owner's daily report (#1100): one
// business day's money, stock, staff and open work, and the signals behind
// its exceptions. It only reads, in one consistent snapshot.
type DailyReportRepository struct {
	repos *Repositories
}

func NewDailyReportRepository(r *Repositories) *DailyReportRepository {
	return &DailyReportRepository{repos: r}
}

// DailyReportScope is the business day to read. Today and Yesterday are
// business dates; Start and End are the instants today begins and ends in
// the workspace's time zone; Now is the current instant.
type DailyReportScope struct {
	Today, Yesterday time.Time
	Start, End, Now  time.Time
}

// Read returns the report for workspaceID, with the exceptions computed by
// domain.OperatingExceptions.
func (r *DailyReportRepository) Read(ctx context.Context, ws int, s DailyReportScope) (domain.DailyReport, error) {
	rep := domain.DailyReport{Day: s.Today, Yesterday: s.Yesterday}
	if ws <= 0 {
		return rep, fmt.Errorf("daily report: no workspace")
	}
	tx, err := r.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return rep, err
	}
	defer tx.Rollback(ctx)
	today, yesterday := dateArg(s.Today), dateArg(s.Yesterday)

	var todayCents, yesterdayCents, counterCents, onlineCents, collectedCents int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(net_cents) FILTER (WHERE business_date = $2::date), 0)::bigint,
		       COUNT(*) FILTER (WHERE sale_count = 1 AND business_date = $2::date),
		       COALESCE(SUM(net_cents) FILTER (WHERE business_date = $3::date), 0)::bigint,
		       COUNT(*) FILTER (WHERE sale_count = 1 AND business_date = $3::date),
		       (SELECT COALESCE(SUM(((o.total - o.tax) * 100)::bigint) FILTER (WHERE o.channel = 'counter'), 0)::bigint
		        FROM orders o WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.order_date = $2::date),
		       (SELECT COALESCE(SUM(((o.total - o.tax) * 100)::bigint) FILTER (WHERE o.channel = 'online_pickup'), 0)::bigint
		        FROM orders o WHERE o.workspace_id = $1 AND o.status = 'fulfilled' AND o.order_date = $2::date),
		       (SELECT COALESCE(SUM(cents), 0)::bigint FROM financial_tender_events
		        WHERE workspace_id = $1 AND business_date = $2::date)
		FROM financial_sales_events
		WHERE workspace_id = $1 AND business_date IN ($2::date, $3::date)`,
		ws, today, yesterday).Scan(&todayCents, &rep.OrdersToday, &yesterdayCents, &rep.OrdersYesterday,
		&counterCents, &onlineCents, &collectedCents); err != nil {
		return rep, fmt.Errorf("daily report sales: %w", err)
	}
	rep.SalesToday, rep.SalesYesterday = domain.Dollars(todayCents), domain.Dollars(yesterdayCents)
	rep.CounterSales, rep.OnlineSales = domain.Dollars(counterCents), domain.Dollars(onlineCents)
	rep.CollectedToday = domain.Dollars(collectedCents)

	profit, err := readProfit(ctx, tx, ws, s.Today, s.Today)
	if err != nil {
		return rep, fmt.Errorf("daily report profit: %w", err)
	}
	gross, known := profit.GrossProfit()
	rep.GrossProfit, rep.GrossProfitKnown, rep.MissingSalesCosts = domain.Dollars(gross), known, profit.MissingOrders

	// Manual ledger expenses plus posted operating and other expense
	// journals (groups 6 and 8). The two are separate records: ledger
	// entries are not copied into journals.
	var expenseCents int64
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT COALESCE(SUM(amount * 100), 0)::bigint FROM ledger_entries
		        WHERE workspace_id = $1 AND kind = 'expense' AND entry_date = $2::date)
		     + (SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
		        FROM accounting_lines l
		        JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
		        JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
		        WHERE l.workspace_id = $1 AND j.posted AND j.entry_date = $2::date AND a.account_group IN (6, 8))`,
		ws, today).Scan(&expenseCents); err != nil {
		return rep, fmt.Errorf("daily report expenses: %w", err)
	}
	rep.ExpensesToday = domain.Dollars(expenseCents)

	var inventoryCents int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(round(stock_quantity * cost * 100)) FILTER (WHERE stock_quantity > 0), 0)::bigint,
		       COUNT(*) FILTER (WHERE stock_quantity > 0),
		       COUNT(*) FILTER (WHERE stock_quantity > 0 AND cost = 0),
		       COUNT(*) FILTER (WHERE stock_quantity <= 0),
		       COUNT(*) FILTER (WHERE stock_quantity > 0 AND reorder_level > 0 AND stock_quantity <= reorder_level)
		FROM products WHERE workspace_id = $1 AND status = 'active'`, ws).Scan(
		&inventoryCents, &rep.StockedProducts, &rep.ProductsCostUnset, &rep.OutOfStock, &rep.AtReorder); err != nil {
		return rep, fmt.Errorf("daily report inventory: %w", err)
	}
	rep.InventoryCost = domain.Dollars(inventoryCents)

	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(EXTRACT(EPOCH FROM
		         LEAST(COALESCE(t.clock_out, $4), $3) - GREATEST(t.clock_in, $2))), 0)::float8 / 3600,
		       COUNT(*) FILTER (WHERE t.clock_out IS NULL),
		       (SELECT COUNT(*) FROM tasks WHERE workspace_id = $1 AND status IN ('todo', 'in_progress')
		          AND due_date IS NOT NULL AND due_date <= $5::date)
		FROM time_entries t JOIN staff st ON st.id = t.staff_id
		WHERE st.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, $4) > $2`,
		ws, s.Start, s.End, s.Now, today).Scan(&rep.StaffHours, &rep.ClockedIn, &rep.TasksDue); err != nil {
		return rep, fmt.Errorf("daily report staff: %w", err)
	}

	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE o.channel = 'counter'),
		       COUNT(*) FILTER (WHERE o.channel = 'online_pickup' AND COALESCE(p.stage, 'new') IN ('new', 'accepted', 'preparing')),
		       COUNT(*) FILTER (WHERE o.channel = 'online_pickup' AND p.stage = 'ready'),
		       (SELECT COUNT(*) FROM owner_decisions WHERE workspace_id = $1 AND status = 'pending'
		          AND (expires_at IS NULL OR expires_at > $2))
		FROM orders o LEFT JOIN pickup_workflows p ON p.order_id = o.id
		WHERE o.workspace_id = $1 AND o.status = 'open'`, ws, s.Now).Scan(
		&rep.OpenCounterOrders, &rep.PickupsWaiting, &rep.PickupsReady, &rep.PendingDecisions); err != nil {
		return rep, fmt.Errorf("daily report orders: %w", err)
	}

	sig := domain.OperatingSignals{Now: s.Now}
	if sig.Products, err = readProductSignals(ctx, tx, ws, s.Today); err != nil {
		return rep, err
	}
	if sig.Pickups, sig.OpenOrders, err = readOpenWorkSignals(ctx, tx, ws, s.Today); err != nil {
		return rep, err
	}
	if sig.Expenses, err = readExpenseSignals(ctx, tx, ws, s.Today); err != nil {
		return rep, err
	}
	rep.Exceptions = domain.OperatingExceptions(sig)
	return rep, nil
}

// readProductSignals lists active products with their recent unit sales
// (fulfilled orders by business date, in stock units) and units still on
// open purchase orders.
func readProductSignals(ctx context.Context, tx pgx.Tx, ws int, today time.Time) ([]domain.ProductSignal, error) {
	rows, err := tx.Query(ctx, `
		WITH sold AS (
			SELECT i.product_id,
			       SUM(i.quantity * i.pack_units) FILTER (WHERE o.order_date > $2::date - $3::int) AS recent,
			       SUM(i.quantity * i.pack_units) AS slow
			FROM orders o JOIN order_items i ON i.order_id = o.id
			WHERE o.workspace_id = $1 AND o.status = 'fulfilled'
			  AND o.order_date > $2::date - $4::int AND o.order_date <= $2::date
			GROUP BY i.product_id
		), ordered AS (
			SELECT l.product_id, SUM(l.ordered_units - l.received_units - l.cancelled_units) AS units
			FROM purchase_order_lines l
			JOIN purchase_orders po ON po.workspace_id = l.workspace_id AND po.id = l.po_id
			WHERE l.workspace_id = $1 AND po.status IN ('approved', 'sent', 'partly_received')
			GROUP BY l.product_id
		)
		SELECT p.id, p.name, p.sku, p.unit, p.stock_quantity, p.reorder_level,
		       p.price::float8, p.cost::float8,
		       COALESCE(s.recent, 0)::int, COALESCE(s.slow, 0)::int, GREATEST(COALESCE(o.units, 0), 0)::int,
		       GREATEST($2::date - p.created_at::date, 0)::int
		FROM products p
		LEFT JOIN sold s ON s.product_id = p.id
		LEFT JOIN ordered o ON o.product_id = p.id
		WHERE p.workspace_id = $1 AND p.status = 'active'
		ORDER BY p.id`, ws, dateArg(today), domain.VelocityDays, domain.SlowMoverDays)
	if err != nil {
		return nil, fmt.Errorf("daily report products: %w", err)
	}
	defer rows.Close()
	var out []domain.ProductSignal
	for rows.Next() {
		var p domain.ProductSignal
		if err := rows.Scan(&p.ID, &p.Name, &p.SKU, &p.Unit, &p.Stock, &p.Reorder, &p.Price, &p.Cost,
			&p.SoldRecent, &p.SoldSlowWindow, &p.OnOrder, &p.ListedDays); err != nil {
			return nil, fmt.Errorf("daily report products: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// readOpenWorkSignals lists online pickups still in progress and counter
// orders placed before today that are still open.
func readOpenWorkSignals(ctx context.Context, tx pgx.Tx, ws int, today time.Time) ([]domain.PickupSignal, []domain.OpenOrderSignal, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.number, o.channel, COALESCE(p.stage, 'new'),
		       CASE WHEN p.stage = 'ready' THEN COALESCE(p.ready_at, o.created_at) ELSE o.created_at END,
		       o.order_date
		FROM orders o LEFT JOIN pickup_workflows p ON p.order_id = o.id
		WHERE o.workspace_id = $1 AND o.status = 'open'
		  AND (o.channel = 'online_pickup' OR o.order_date < $2::date)
		ORDER BY o.id
		LIMIT 500`, ws, dateArg(today))
	if err != nil {
		return nil, nil, fmt.Errorf("daily report open work: %w", err)
	}
	defer rows.Close()
	var pickups []domain.PickupSignal
	var open []domain.OpenOrderSignal
	for rows.Next() {
		var number int
		var channel, stage string
		var since, date time.Time
		if err := rows.Scan(&number, &channel, &stage, &since, &date); err != nil {
			return nil, nil, fmt.Errorf("daily report open work: %w", err)
		}
		if channel == domain.OrderChannelOnlinePickup {
			if stage != "collected" {
				pickups = append(pickups, domain.PickupSignal{Number: number, Stage: stage, Since: since})
			}
			continue
		}
		open = append(open, domain.OpenOrderSignal{Number: number, Date: date})
	}
	return pickups, open, rows.Err()
}

// readExpenseSignals compares each expense line's month to date with its
// average over the three full months before. Ledger entries are grouped by
// category and posted journals by account; both are expenses the owner
// recorded or approved.
func readExpenseSignals(ctx context.Context, tx pgx.Tx, ws int, today time.Time) ([]domain.ExpenseSignal, error) {
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	rows, err := tx.Query(ctx, `
		WITH lines AS (
			SELECT category AS name, entry_date AS d, (amount * 100)::bigint AS cents
			FROM ledger_entries
			WHERE workspace_id = $1 AND kind = 'expense' AND entry_date >= $2::date - interval '3 months' AND entry_date <= $3::date
			UNION ALL
			SELECT a.name, j.entry_date, l.debit_cents - l.credit_cents
			FROM accounting_lines l
			JOIN accounting_journals j ON j.workspace_id = l.workspace_id AND j.id = l.journal_id
			JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
			WHERE l.workspace_id = $1 AND j.posted AND a.account_group IN (6, 8)
			  AND j.entry_date >= $2::date - interval '3 months' AND j.entry_date <= $3::date
		)
		SELECT name,
		       COALESCE(SUM(cents) FILTER (WHERE d >= $2::date), 0)::bigint,
		       (COALESCE(SUM(cents) FILTER (WHERE d < $2::date), 0) / 3)::bigint
		FROM lines GROUP BY name ORDER BY name`, ws, dateArg(month), dateArg(today))
	if err != nil {
		return nil, fmt.Errorf("daily report expenses: %w", err)
	}
	defer rows.Close()
	var out []domain.ExpenseSignal
	for rows.Next() {
		var e domain.ExpenseSignal
		if err := rows.Scan(&e.Name, &e.MonthCents, &e.PriorAvgCents); err != nil {
			return nil, fmt.Errorf("daily report expenses: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// dateArg passes a business date to Postgres as YYYY-MM-DD.
func dateArg(t time.Time) string { return t.Format(time.DateOnly) }
