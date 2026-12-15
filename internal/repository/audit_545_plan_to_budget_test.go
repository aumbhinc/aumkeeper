package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Workflow audit #545 (plan assumptions into tasks, budgets and owner
// decisions). The build has startup plans that spawn tasks, owner decisions
// and an executive report, but no targets, budgets or variance (see
// docs/audits/545-plan-to-budget-trace.md). These tests cover what exists.
// All records are synthetic.

func audit545Pool(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Executing a startup plan turns its proposed tasks into work exactly once;
// rerunning, re-approving or running as a non-owner changes nothing.
func TestAudit545StartupPlanRerunDoesNotDuplicateTasks(t *testing.T) {
	ctx := context.Background()
	pool := audit545Pool(t, ctx)
	ws := newWorkspace(t, ctx, pool, "audit545-plan@example.test")
	other := newWorkspace(t, ctx, pool, "audit545-plan-b@example.test")
	repos := New(pool)
	owner := ws.CreatedBy
	member, err := NewAccountRepository(repos).UpsertUser(ctx, "audit545-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	count := func(workspace int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE workspace_id = $1`, workspace).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if _, err := SaveStartupPlan(ctx, repos, ws.ID, member.ID, "Member plan", []string{"x"}); err == nil {
		t.Fatal("a non-owner saved a plan")
	}
	id, err := SaveStartupPlan(ctx, repos, ws.ID, owner, "Open a second counter", []string{"Price the top ten items", "Order opening stock"})
	if err != nil {
		t.Fatal(err)
	}
	if count(ws.ID) != 0 {
		t.Fatal("saving a plan created tasks")
	}
	// Not approved yet, wrong person, wrong store: nothing is created.
	if err := ExecuteStartupPlan(ctx, repos, ws.ID, owner, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("execute before approval: %v", err)
	}
	if err := ApproveStartupPlan(ctx, repos, ws.ID, member.ID, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member approval: %v", err)
	}
	if err := ApproveStartupPlan(ctx, repos, other.ID, other.CreatedBy, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other store approval: %v", err)
	}
	if err := ApproveStartupPlan(ctx, repos, ws.ID, owner, id); err != nil {
		t.Fatal(err)
	}
	var approvedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT approved_at FROM startup_plans WHERE id = $1`, id).Scan(&approvedAt); err != nil {
		t.Fatal(err)
	}
	if err := ApproveStartupPlan(ctx, repos, ws.ID, owner, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second approval: %v", err)
	}
	var again time.Time
	if err := pool.QueryRow(ctx, `SELECT approved_at FROM startup_plans WHERE id = $1`, id).Scan(&again); err != nil || !again.Equal(approvedAt) {
		t.Fatalf("approval record was overwritten: %v vs %v, %v", again, approvedAt, err)
	}
	if err := ExecuteStartupPlan(ctx, repos, ws.ID, member.ID, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member execution: %v", err)
	}
	if err := ExecuteStartupPlan(ctx, repos, other.ID, other.CreatedBy, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other store execution: %v", err)
	}
	if count(ws.ID) != 0 || count(other.ID) != 0 {
		t.Fatal("a refused execution created tasks")
	}
	if err := ExecuteStartupPlan(ctx, repos, ws.ID, owner, id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ExecuteStartupPlan(ctx, repos, ws.ID, owner, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("rerun: %v", err)
		}
	}
	if err := ApproveStartupPlan(ctx, repos, ws.ID, owner, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approving an executed plan: %v", err)
	}
	if count(ws.ID) != 2 || count(other.ID) != 0 {
		t.Fatalf("tasks after reruns: %d here, %d elsewhere; want 2 and 0", count(ws.ID), count(other.ID))
	}
}

// Rerunning the recommendation refresh neither duplicates a recommendation
// nor disturbs one the owner already decided.
func TestAudit545RecommendationRerunKeepsOwnerDecision(t *testing.T) {
	ctx := context.Background()
	pool := audit545Pool(t, ctx)
	ws := newWorkspace(t, ctx, pool, "audit545-rec@example.test")
	repos := New(pool)
	repo := NewOwnerDecisionRepository(repos)
	owner := ws.CreatedBy
	if _, err := pool.Exec(ctx, "INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Review stock', CURRENT_DATE - 3)", ws.ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := repo.Refresh(ctx, ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := repo.List(ctx, ws.ID, owner)
	if err != nil || len(rows) != 1 || rows[0].Status != "pending" {
		t.Fatalf("after reruns: %+v, %v", rows, err)
	}
	id := rows[0].ID
	if err := repo.Decide(ctx, ws.ID, owner, id, "approved", "Assign Monday"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := repo.Refresh(ctx, ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	rows, err = repo.List(ctx, ws.ID, owner)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Status != "approved" || rows[0].Reason != "Assign Monday" || rows[0].ActorID != owner {
		t.Fatalf("approved decision after reruns: %+v, %v", rows, err)
	}
	var audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM owner_decision_audit WHERE workspace_id = $1`, ws.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit rows = %d, %v", audits, err)
	}
	// An approved decision cannot be decided twice.
	if err := repo.Decide(ctx, ws.ID, owner, id, "rejected", "changed mind"); err == nil {
		t.Fatal("a decided recommendation was decided again")
	}
}

// Assigning, finishing, rejecting, reopening and cancelling tasks never moves
// a financial figure; the executive report follows source transactions and
// the requested period only.
func TestAudit545TaskProgressDoesNotChangeFinancials(t *testing.T) {
	ctx := context.Background()
	pool := audit545Pool(t, ctx)
	ws := newWorkspace(t, ctx, pool, "audit545-fin@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	customer, err := NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Fixture", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "P545", Name: "Thing", Unit: "each", Price: 25, Cost: 10, StockQuantity: 100, Status: "active"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	orders := NewOrderRepository(repos)
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	sell := func(day, qty int) {
		t.Helper()
		if _, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: customer.ID, OrderDate: d(day), CreatedBy: actor, Status: domain.OrderStatusOpen,
			Items: []domain.OrderItem{{ProductID: product.ID, Quantity: qty}}},
			[]domain.InvoicePayment{{Amount: float64(25 * qty), Method: domain.PayCash}}, actor.ID, d(day)); err != nil {
			t.Fatal(err)
		}
	}
	sell(3, 30) // $750
	sell(4, 10) // $250

	reports := NewReportRepository(repos)
	report := func(from, to int) domain.ExecutiveSummary {
		t.Helper()
		r, err := reports.Executive(ctx, ws.ID, d(from), d(to), d(10), d(from), d(to).AddDate(0, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// Period handling: the same sales, read over different periods.
	whole, first, second, empty := report(3, 4), report(3, 3), report(4, 4), report(6, 7)
	if whole.Sales != 1000 || first.Sales != 750 || second.Sales != 250 || first.Sales+second.Sales != whole.Sales {
		t.Fatalf("sales by period: whole %v first %v second %v", whole.Sales, first.Sales, second.Sales)
	}
	if whole.Collected != 1000 || first.Collected != 750 {
		t.Fatalf("collected by period: whole %v first %v", whole.Collected, first.Collected)
	}
	if empty.Sales != 0 || empty.Orders != 0 || empty.Collected != 0 {
		t.Fatalf("an empty period reported figures: %+v", empty)
	}
	var source float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(total - tax), 0)::float8 FROM orders WHERE workspace_id = $1 AND status = 'fulfilled'`, ws.ID).Scan(&source); err != nil || source != whole.Sales {
		t.Fatalf("report sales %v vs source orders %v, %v", whole.Sales, source, err)
	}

	type books struct {
		orders, invoices, payments, ledger, journal int
		total, paid                                 float64
	}
	snapshot := func() books {
		t.Helper()
		var b books
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM orders WHERE workspace_id = $1),
			(SELECT count(*) FROM invoices WHERE workspace_id = $1),
			(SELECT count(*) FROM invoice_payments WHERE workspace_id = $1),
			(SELECT count(*) FROM ledger_entries WHERE workspace_id = $1),
			(SELECT count(*) FROM accounting_journals WHERE workspace_id = $1),
			(SELECT COALESCE(sum(total), 0)::float8 FROM orders WHERE workspace_id = $1),
			(SELECT COALESCE(sum(amount_paid), 0)::float8 FROM invoices WHERE workspace_id = $1)`, ws.ID).
			Scan(&b.orders, &b.invoices, &b.payments, &b.ledger, &b.journal, &b.total, &b.paid); err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := snapshot()

	tasks := NewTaskRepository(repos)
	dashboard := &dashboardRepository{repos: repos}
	past := d(1)
	mk := func(title string, check bool) domain.Task {
		t.Helper()
		task, err := tasks.Create(ctx, domain.Task{WorkspaceID: ws.ID, Title: title, Priority: "high", Status: domain.TaskTodo, DueDate: &past, NeedsCheck: check, CreatedBy: actor.ID})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	counts, err := dashboard.Counts(ctx, ws.ID, d(10))
	if err != nil || counts.OverdueTasks != 0 {
		t.Fatalf("no tasks yet: %+v, %v", counts, err)
	}
	reviewed, cancelled := mk("Raise average sale to $75", true), mk("Run weekend promotion", false)
	counts, err = dashboard.Counts(ctx, ws.ID, d(10))
	if err != nil || counts.OverdueTasks != 2 {
		t.Fatalf("overdue tasks = %d, %v; want 2", counts.OverdueTasks, err)
	}

	// Execute, reject, rework, approve, reopen; cancel and reopen another.
	steps := []func() error{
		func() error { return tasks.SetStatus(ctx, ws.ID, reviewed.ID, domain.TaskInProgress, d(10)) },
		func() error { return tasks.SetStatus(ctx, ws.ID, reviewed.ID, domain.TaskDone, d(10)) }, // waits for a check
		func() error { return tasks.Check(ctx, ws.ID, reviewed.ID, false, "Evidence missing", actor.ID, d(10)) },
		func() error { return tasks.SetStatus(ctx, ws.ID, reviewed.ID, domain.TaskDone, d(10)) },
		func() error { return tasks.Check(ctx, ws.ID, reviewed.ID, true, "", actor.ID, d(10)) },
		func() error { return tasks.SetStatus(ctx, ws.ID, reviewed.ID, domain.TaskTodo, d(11)) }, // reopened
		func() error { return tasks.Cancel(ctx, ws.ID, cancelled.ID, "Not needed", d(10)) },
		func() error { return tasks.SetStatus(ctx, ws.ID, cancelled.ID, domain.TaskTodo, d(11)) },
		func() error { return tasks.SetStatus(ctx, ws.ID, cancelled.ID, domain.TaskDone, d(11)) },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if after := snapshot(); after != before {
			t.Fatalf("step %d moved financial records: %+v -> %+v", i, before, after)
		}
		if got := report(3, 4); got.Sales != whole.Sales || got.Collected != whole.Collected || got.Invoiced != whole.Invoiced || got.Outstanding != whole.Outstanding {
			t.Fatalf("step %d changed the executive report: %+v", i, got)
		}
	}
	got, err := tasks.Get(ctx, ws.ID, reviewed.ID)
	if err != nil || got.Status != domain.TaskTodo {
		t.Fatalf("reopened task: %+v, %v", got, err)
	}
	counts, err = dashboard.Counts(ctx, ws.ID, d(10))
	if err != nil || counts.OverdueTasks != 1 {
		t.Fatalf("overdue after review and reopen = %d, %v; want 1 (the reopened task)", counts.OverdueTasks, err)
	}
}
