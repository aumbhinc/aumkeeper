package repository

import (
	"context"
	"fmt"
	"time"
)

// DashboardCounts are a workspace's headline numbers.
type DashboardCounts struct {
	Staff          int
	ActiveStaff    int
	Customers      int
	Products       int
	Orders         int // every order ever placed, any status
	Members        int // people who can sign in to the workspace
	PendingInvites int
	HasShifts      bool // at least one shift was ever clocked
	OpenTasks      int
	OverdueTasks   int // unfinished and due before today

	LifecycleStage    string
	HasStartupPlan    bool
	HasSale           bool
	HasPublishedStore bool

	// First-run guide (#50): add staff, assign a task, rate it.
	AssignedTasks     int  // tasks ever given to a staff member
	Reviews           int  // task ratings ever saved
	TaskToRate        int  // newest finished, assigned, unrated task; 0 if none
	TaskToRateStaff   int  // who did TaskToRate
	FirstRunDismissed bool // the owner hid the guide
}

// DashboardBusiness is the money side of the dashboard. Sales are fulfilled orders net of tax, by order date.
type DashboardBusiness struct {
	SalesToday     float64
	OrdersToday    int
	SalesWeekAgo   float64 // the same weekday last week
	SalesMonth     float64 // the 1st of this month through today
	OrdersMonth    int
	SalesPrevMonth float64 // the same days of last month

	CollectedToday float64 // recorded invoice payments, all methods
	CollectedMonth float64

	Owed         float64 // unpaid invoices
	Overdue      float64 // unpaid and past due
	OverdueCount int

	OpenOrders int // placed but not yet fulfilled
	Restock    int // active products out of stock or at their reorder level
	Uncounted  int // active products nobody has counted yet, not in Restock

	Last7 []DailySales // oldest first, ending today
}

// DailySales is one day's sales.
type DailySales struct {
	Day    time.Time
	Amount float64
}

// DashboardOrder is one recent order.
type DashboardOrder struct {
	ID       int
	Number   int
	Date     time.Time
	Status   string
	Total    float64
	Customer string
}

// DashboardRepository reads the dashboard's numbers.
type DashboardRepository interface {
	Counts(ctx context.Context, workspaceID int, today time.Time) (DashboardCounts, error)
	// DismissFirstRun hides the first-run guide for the whole workspace.
	DismissFirstRun(ctx context.Context, workspaceID int) error
	SetLifecycleStage(ctx context.Context, workspaceID, userID int, stage string) error
	// Business reads sales and money owed. today and monthStart are
	// dates in the workspace's time zone; prevStart and prevEnd bound the
	// same days of the previous month.
	Business(ctx context.Context, workspaceID int, today, monthStart, prevStart, prevEnd time.Time) (DashboardBusiness, error)
	RecentOrders(ctx context.Context, workspaceID, limit int) ([]DashboardOrder, error)
}

type dashboardRepository struct {
	repos *Repositories
}

func NewDashboardRepository(r *Repositories) DashboardRepository {
	return &dashboardRepository{repos: r}
}

func (r *dashboardRepository) Counts(ctx context.Context, workspaceID int, today time.Time) (DashboardCounts, error) {
	return readDashboardCounts(ctx, r.repos.DB, workspaceID, today)
}

func readDashboardCounts(ctx context.Context, db db, workspaceID int, today time.Time) (DashboardCounts, error) {
	var c DashboardCounts
	err := db.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM staff WHERE workspace_id = $1),
			(SELECT count(*) FROM staff WHERE workspace_id = $1 AND status = 'active'),
			(SELECT count(*) FROM customers WHERE workspace_id = $1),
			(SELECT count(*) FROM products WHERE workspace_id = $1),
			(SELECT count(*) FROM orders WHERE workspace_id = $1),
			(SELECT count(*) FROM workspace_members WHERE workspace_id = $1),
			(SELECT count(*) FROM invitations
			  WHERE workspace_id = $1 AND accepted_at IS NULL AND expires_at > NOW()),
			EXISTS (SELECT 1 FROM time_entries t JOIN staff s ON s.id = t.staff_id
			  WHERE s.workspace_id = $1),
			(SELECT count(*) FROM tasks WHERE workspace_id = $1 AND status IN ('todo', 'in_progress')),
			(SELECT count(*) FROM tasks WHERE workspace_id = $1 AND status IN ('todo', 'in_progress')
			  AND due_date < $2::date),
			(SELECT count(*) FROM tasks WHERE workspace_id = $1 AND staff_id IS NOT NULL),
			(SELECT count(*) FROM task_reviews WHERE workspace_id = $1 AND kind = 'task'),
			COALESCE((SELECT t.id FROM tasks t
			  WHERE t.workspace_id = $1 AND t.staff_id IS NOT NULL AND t.status = 'done'
			    AND NOT EXISTS (SELECT 1 FROM task_reviews v WHERE v.task_id = t.id AND v.workspace_id = t.workspace_id)
			  ORDER BY t.completed_at DESC NULLS LAST, t.id DESC LIMIT 1), 0),
			COALESCE((SELECT t.staff_id FROM tasks t
			  WHERE t.workspace_id = $1 AND t.staff_id IS NOT NULL AND t.status = 'done'
			    AND NOT EXISTS (SELECT 1 FROM task_reviews v WHERE v.task_id = t.id AND v.workspace_id = t.workspace_id)
			  ORDER BY t.completed_at DESC NULLS LAST, t.id DESC LIMIT 1), 0),
			COALESCE((SELECT first_run_dismissed_at IS NOT NULL FROM workspaces WHERE id = $1), false),
			COALESCE((SELECT lifecycle_stage FROM workspaces WHERE id = $1), ''),
			EXISTS (SELECT 1 FROM startup_plans WHERE workspace_id = $1),
			EXISTS (SELECT 1 FROM orders WHERE workspace_id = $1 AND status = 'fulfilled'),
			EXISTS (SELECT 1 FROM storefronts WHERE workspace_id = $1 AND enabled)
	`, workspaceID, today.Format("2006-01-02")).Scan(
		&c.Staff, &c.ActiveStaff, &c.Customers, &c.Products, &c.Orders,
		&c.Members, &c.PendingInvites, &c.HasShifts, &c.OpenTasks, &c.OverdueTasks,
		&c.AssignedTasks, &c.Reviews, &c.TaskToRate, &c.TaskToRateStaff, &c.FirstRunDismissed,
		&c.LifecycleStage, &c.HasStartupPlan, &c.HasSale, &c.HasPublishedStore,
	)
	if err != nil {
		return DashboardCounts{}, fmt.Errorf("dashboard counts: %w", err)
	}
	return c, nil
}

func (r *dashboardRepository) DismissFirstRun(ctx context.Context, workspaceID int) error {
	_, err := r.repos.DB.Exec(ctx,
		`UPDATE workspaces SET first_run_dismissed_at = COALESCE(first_run_dismissed_at, NOW()) WHERE id = $1`, workspaceID)
	if err != nil {
		return fmt.Errorf("dismiss first run: %w", err)
	}
	return nil
}

func (r *dashboardRepository) SetLifecycleStage(ctx context.Context, workspaceID, userID int, stage string) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE workspaces SET lifecycle_stage = $3
		WHERE id = $1 AND EXISTS (
			SELECT 1 FROM workspace_members
			WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'
		)`, workspaceID, userID, stage)
	if err != nil {
		return fmt.Errorf("save lifecycle stage: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

func (r *dashboardRepository) Business(ctx context.Context, ws int, today, monthStart, prevStart, prevEnd time.Time) (DashboardBusiness, error) {
	return readDashboardBusiness(ctx, r.repos.DB, ws, today, monthStart, prevStart, prevEnd)
}

func readDashboardBusiness(ctx context.Context, db db, ws int, today, monthStart, prevStart, prevEnd time.Time) (DashboardBusiness, error) {
	var b DashboardBusiness
	day := func(t time.Time) string { return t.Format("2006-01-02") }

	err := db.QueryRow(ctx, `
		WITH sales_events AS (
			SELECT business_date AS order_date, net_cents / 100.0 AS net, sale_count = 1 AS sale
			FROM financial_sales_events WHERE workspace_id = $1
		), collections AS (
			SELECT business_date AS paid_on, cents / 100.0 AS amount
			FROM financial_tender_events
			WHERE workspace_id = $1 AND business_date BETWEEN $3::date AND $2::date
		), o AS (
			SELECT
				COALESCE(SUM(net) FILTER (WHERE order_date = $2::date), 0)::float8 AS today,
				COUNT(*) FILTER (WHERE sale AND order_date = $2::date) AS today_n,
				COALESCE(SUM(net) FILTER (WHERE order_date = $2::date - 7), 0)::float8 AS week_ago,
				COALESCE(SUM(net) FILTER (WHERE order_date >= $3::date), 0)::float8 AS month,
				COUNT(*) FILTER (WHERE sale AND order_date >= $3::date) AS month_n,
				COALESCE(SUM(net) FILTER (WHERE order_date BETWEEN $4::date AND $5::date), 0)::float8 AS prev
			FROM sales_events
			WHERE order_date BETWEEN LEAST($4::date, $2::date - 7) AND $2::date
		), i AS (
			SELECT COALESCE(SUM(amount - amount_paid), 0)::float8 AS owed,
			       COALESCE(SUM(amount - amount_paid) FILTER (WHERE due_date < $2::date), 0)::float8 AS overdue,
			       COUNT(*) FILTER (WHERE due_date < $2::date) AS overdue_n
			FROM invoices WHERE workspace_id = $1 AND status = 'unpaid'
		)
		SELECT o.today, o.today_n, o.week_ago, o.month, o.month_n, o.prev,
		       i.owed, i.overdue, i.overdue_n,
		       (SELECT COALESCE(SUM(amount), 0)::float8 FROM collections WHERE paid_on = $2::date),
		       (SELECT COALESCE(SUM(amount), 0)::float8 FROM collections WHERE paid_on BETWEEN $3::date AND $2::date),
		       (SELECT count(*) FROM orders WHERE workspace_id = $1 AND status = 'open'),
		       (SELECT count(*) FROM products p WHERE p.workspace_id = $1 AND `+onReorderList+`),
		       (SELECT count(*) FROM products p WHERE p.workspace_id = $1 AND p.status = 'active' AND `+neverCounted("$1")+`)
		FROM o, i`,
		ws, day(today), day(monthStart), day(prevStart), day(prevEnd)).Scan(
		&b.SalesToday, &b.OrdersToday, &b.SalesWeekAgo, &b.SalesMonth, &b.OrdersMonth, &b.SalesPrevMonth,
		&b.Owed, &b.Overdue, &b.OverdueCount, &b.CollectedToday, &b.CollectedMonth, &b.OpenOrders, &b.Restock, &b.Uncounted)
	if err != nil {
		return DashboardBusiness{}, fmt.Errorf("dashboard business: %w", err)
	}

	rows, err := db.Query(ctx, `
		WITH sales_events AS (
			SELECT business_date AS order_date, net_cents / 100.0 AS net
			FROM financial_sales_events
			WHERE workspace_id = $1 AND business_date BETWEEN $2::date - 6 AND $2::date
		)
		SELECT d::date, COALESCE(SUM(e.net), 0)::float8
		FROM generate_series($2::date - 6, $2::date, interval '1 day') d
		LEFT JOIN sales_events e ON e.order_date = d::date
		GROUP BY d ORDER BY d`, ws, day(today))
	if err != nil {
		return DashboardBusiness{}, fmt.Errorf("dashboard daily sales: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d DailySales
		if err := rows.Scan(&d.Day, &d.Amount); err != nil {
			return DashboardBusiness{}, fmt.Errorf("scan daily sales: %w", err)
		}
		b.Last7 = append(b.Last7, d)
	}
	if err := rows.Err(); err != nil {
		return DashboardBusiness{}, fmt.Errorf("dashboard daily sales: %w", err)
	}
	return b, nil
}

func (r *dashboardRepository) RecentOrders(ctx context.Context, ws, limit int) ([]DashboardOrder, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.id, o.number, o.order_date, o.status, o.total::float8,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company)
		FROM orders o JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
		WHERE o.workspace_id = $1
		ORDER BY o.created_at DESC, o.id DESC
		LIMIT $2`, ws, limit)
	if err != nil {
		return nil, fmt.Errorf("recent orders: %w", err)
	}
	defer rows.Close()
	var out []DashboardOrder
	for rows.Next() {
		var o DashboardOrder
		if err := rows.Scan(&o.ID, &o.Number, &o.Date, &o.Status, &o.Total, &o.Customer); err != nil {
			return nil, fmt.Errorf("scan recent order: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
