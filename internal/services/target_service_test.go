package services

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMeasureTargetStates(t *testing.T) {
	d := func(m time.Month, day int) time.Time { return time.Date(2026, m, day, 0, 0, 0, 0, time.UTC) }
	target := domain.Target{Measure: domain.TargetSales, TargetCents: 100000, PeriodStart: d(12, 1), PeriodEnd: d(12, 31)}
	sold := func(dollars float64, orders int) domain.ExecutiveSummary {
		return domain.ExecutiveSummary{Sales: dollars, Orders: orders}
	}
	for _, c := range []struct {
		name    string
		rep     domain.ExecutiveSummary
		today   time.Time
		state   string
		percent int
		gap     int64
		known   bool
	}{
		{"750 of 1000", sold(750, 2), d(12, 10), "inprogress", 75, 25000, true},
		{"no data is not zero", sold(0, 0), d(12, 10), "nodata", 0, 0, false},
		{"before the period starts", sold(0, 0), d(11, 30), "upcoming", 0, 0, false},
		{"reached", sold(1000, 4), d(12, 10), "reached", 100, 0, true},
		{"passed", sold(1250, 5), d(12, 10), "reached", 125, -25000, true},
		{"period over, short", sold(750, 2), d(1, 5).AddDate(1, 0, 0), "missed", 75, 25000, true},
		{"orders netting to zero are data", sold(0, 2), d(12, 10), "inprogress", 0, 100000, true},
	} {
		p := MeasureTarget(target, c.rep, c.today)
		if p.State != c.state || p.Percent != c.percent || p.GapCents != c.gap || p.Actual.Known != c.known {
			t.Errorf("%s: %+v", c.name, p)
		}
	}
	// A new period starts from its own figures: rollover reads December's
	// sales for December and nothing for January.
	jan := target
	jan.PeriodStart, jan.PeriodEnd = d(1, 1).AddDate(1, 0, 0), d(1, 31).AddDate(1, 0, 0)
	if p := MeasureTarget(jan, domain.ExecutiveSummary{}, d(12, 31)); p.State != "upcoming" {
		t.Errorf("January target in December: %+v", p)
	}
}

// Pace is where even progress would be by the end of today (#465): on
// December 10 of a 31-day December, 10/31 of a $1,000 target is $322.58.
func TestMeasureTargetPace(t *testing.T) {
	d := func(m time.Month, day int) time.Time { return time.Date(2026, m, day, 0, 0, 0, 0, time.UTC) }
	target := domain.Target{Measure: domain.TargetSales, TargetCents: 100000, PeriodStart: d(12, 1), PeriodEnd: d(12, 31)}
	sold := func(dollars float64) domain.ExecutiveSummary {
		return domain.ExecutiveSummary{Sales: dollars, Orders: 1}
	}
	for _, c := range []struct {
		name  string
		sales float64
		today time.Time
		pace  int64
		ahead bool
	}{
		{"behind on day 10", 200, d(12, 10), 32258, false},
		{"ahead on day 10", 400, d(12, 10), 32258, true},
		{"exactly on pace counts as ahead", 322.58, d(12, 10), 32258, true},
		{"first day", 40, d(12, 1), 3226, true},
		{"last day, short", 900, d(12, 31), 100000, false},
		// The time of day never moves the pace: dates are business days.
		{"late in the day", 200, d(12, 10).Add(23 * time.Hour), 32258, false},
	} {
		p := MeasureTarget(target, sold(c.sales), c.today)
		if p.State != "inprogress" || p.PaceCents != c.pace || p.AheadOfPace != c.ahead {
			t.Errorf("%s: state %s pace %d ahead %v; want pace %d ahead %v", c.name, p.State, p.PaceCents, p.AheadOfPace, c.pace, c.ahead)
		}
	}
	// No pace outside the period, without data, or once settled.
	for name, p := range map[string]domain.TargetProgress{
		"upcoming": MeasureTarget(target, sold(0), d(11, 30)),
		"no data":  MeasureTarget(target, domain.ExecutiveSummary{}, d(12, 10)),
		"reached":  MeasureTarget(target, sold(1000), d(12, 10)),
		"missed":   MeasureTarget(target, sold(500), d(1, 2).AddDate(1, 0, 0)),
	} {
		if p.PaceCents != 0 || p.AheadOfPace {
			t.Errorf("%s has a pace: %+v", name, p)
		}
	}
	// A one-day target's pace is the whole target.
	one := domain.Target{Measure: domain.TargetSales, TargetCents: 5000, PeriodStart: d(12, 10), PeriodEnd: d(12, 10)}
	if p := MeasureTarget(one, sold(20), d(12, 10)); p.PaceCents != 5000 || p.AheadOfPace {
		t.Errorf("one-day target: %+v", p)
	}
}

func TestTargetFormValidation(t *testing.T) {
	s := NewTargetService(nil, nil, nil) // validation happens before the repository is used
	ok := TargetForm{Measure: "sales", Target: "1000", From: "2026-12-01", To: "2026-12-31"}
	for name, mut := range map[string]func(*TargetForm){
		"unknown measure": func(f *TargetForm) { f.Measure = "margin" },
		"zero target":     func(f *TargetForm) { f.Target = "0" },
		"bad target":      func(f *TargetForm) { f.Target = "ten" },
		"bad budget":      func(f *TargetForm) { f.Budget = "-5" },
		"bad date":        func(f *TargetForm) { f.From = "12/01/2026" },
		"bad owner":       func(f *TargetForm) { f.Owner = "me" },
	} {
		f := ok
		mut(&f)
		if _, err := s.Save(context.Background(), 1, 1, f); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f := ok
	f.To = "2026-11-01"
	if _, err := s.Save(context.Background(), 1, 1, f); !errors.Is(err, ErrReportRange) {
		t.Errorf("backwards period: %v", err)
	}
	f.To = "2028-01-01"
	if _, err := s.Save(context.Background(), 1, 1, f); !errors.Is(err, ErrReportRange) {
		t.Errorf("too long: %v", err)
	}
	if err := s.Revise(context.Background(), 1, 1, 1, "900", "", "  "); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("revision without a reason: %v", err)
	}
}

// Integration test: needs TEST_DATABASE_URL (a disposable database).
func TestTargetServiceIntegration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	mkWorkspace := func(email string) (domain.Workspace, domain.User) {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: email})
		if err != nil {
			t.Fatal(err)
		}
		return ws, u
	}
	ws, owner := mkWorkspace("targets-owner@example.test")
	other, otherOwner := mkWorkspace("targets-other@example.test")
	member, err := accounts.UpsertUser(ctx, "targets-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", ws.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	d := func(m time.Month, day int) time.Time { return time.Date(2026, m, day, 0, 0, 0, 0, time.UTC) }
	reports := NewReportService(repository.NewReportRepository(repos), time.UTC)
	now := d(12, 10).Add(12 * time.Hour)
	reports.now = func() time.Time { return now }
	targets := NewTargetService(repository.NewTargetRepository(repos), reports, repository.NewTeamRepository(repos))

	// $750 of real sales on Dec 3, recorded as an order.
	customer, err := repository.NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Fixture", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	actor := domain.User{ID: owner.ID}
	product, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "T465", Name: "Thing", Unit: "each", Price: 25, Cost: 10, StockQuantity: 100, Status: "active"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.NewOrderRepository(repos).CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, CustomerID: customer.ID, OrderDate: d(12, 3), CreatedBy: actor, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 30}}},
		[]domain.InvoicePayment{{Amount: 750, Method: domain.PayCash}}, actor.ID, d(12, 3)); err != nil {
		t.Fatal(err)
	}

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	december := TargetForm{Measure: "sales", Baseline: "500", Target: "1000", Budget: "200", From: "2026-12-01", To: "2026-12-31"}

	// A member cannot set, approve or revise one; nothing is written.
	if _, err := targets.Save(ctx, ws.ID, member.ID, december); !errors.Is(err, repository.ErrTargetForbidden) {
		t.Fatalf("member save: %v", err)
	}
	if n := count("SELECT count(*) FROM workspace_targets"); n != 0 {
		t.Fatalf("member save wrote %d targets", n)
	}

	// Create with baseline, period, owner and budget.
	saved, err := targets.Save(ctx, ws.ID, owner.ID, december)
	if err != nil {
		t.Fatal(err)
	}
	if saved.TargetCents != 100000 || saved.BaselineCents == nil || *saved.BaselineCents != 50000 || saved.BudgetCents == nil || *saved.BudgetCents != 20000 ||
		saved.OwnerUserID != owner.ID || !saved.PeriodStart.Equal(d(12, 1)) || !saved.PeriodEnd.Equal(d(12, 31)) || saved.Status != domain.TargetDraft {
		t.Fatalf("saved target: %+v", saved)
	}
	if err := targets.Approve(ctx, ws.ID, member.ID, saved.ID); !errors.Is(err, repository.ErrTargetForbidden) {
		t.Fatalf("member approve: %v", err)
	}

	// Saving again (a double click or a re-run) does not duplicate.
	for i := 0; i < 3; i++ {
		if _, err := targets.Save(ctx, ws.ID, owner.ID, december); err != nil {
			t.Fatal(err)
		}
	}
	if n := count("SELECT count(*) FROM workspace_targets WHERE workspace_id = $1", ws.ID); n != 1 {
		t.Fatalf("%d targets after re-saving", n)
	}
	// An owner who is not in this workspace is refused.
	bad := december
	bad.Owner = strconv.Itoa(otherOwner.ID)
	if _, err := targets.Save(ctx, ws.ID, owner.ID, bad); !errors.Is(err, repository.ErrTargetOwner) {
		t.Fatalf("outside owner: %v", err)
	}

	// $750 actual against $1,000: 75 percent, a $250 gap, from the orders.
	progress := func(wsID int) []domain.TargetProgress {
		t.Helper()
		p, err := targets.Progress(ctx, wsID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := progress(ws.ID)
	if len(p) != 1 || p[0].State != "inprogress" || !p[0].Actual.Known || p[0].Actual.Cents != 75000 || p[0].Percent != 75 || p[0].GapCents != 25000 {
		t.Fatalf("progress: %+v", p)
	}

	// A period with no sales says "no data yet", not zero.
	if _, err := targets.Save(ctx, ws.ID, owner.ID, TargetForm{Measure: "sales", Target: "500", From: "2026-11-01", To: "2026-11-30"}); err != nil {
		t.Fatal(err)
	}
	if p = progress(ws.ID); len(p) != 2 || p[1].State != "nodata" || p[1].Actual.Known {
		t.Fatalf("empty period: %+v", p)
	}

	// Approve once; approving again changes and records nothing more.
	if err := targets.Approve(ctx, ws.ID, owner.ID, saved.ID); err != nil {
		t.Fatal(err)
	}
	if err := targets.Approve(ctx, ws.ID, owner.ID, saved.ID); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count(*) FROM workspace_target_changes WHERE target_id = $1 AND action = 'approved'", saved.ID); n != 1 {
		t.Fatalf("%d approval records", n)
	}

	// An approved target is not overwritten by saving again, even with a new value.
	changed := december
	changed.Target = "5000"
	if _, err := targets.Save(ctx, ws.ID, owner.ID, changed); !errors.Is(err, repository.ErrTargetApproved) {
		t.Fatalf("overwrite: %v", err)
	}
	var cents int64
	if err := pool.QueryRow(ctx, "SELECT target_cents FROM workspace_targets WHERE id = $1", saved.ID).Scan(&cents); err != nil || cents != 100000 {
		t.Fatalf("approved target is %d, %v", cents, err)
	}

	// Completing tasks changes neither the target nor the actual.
	before := progress(ws.ID)
	tasks := repository.NewTaskRepository(repos)
	task, err := tasks.Create(ctx, domain.Task{WorkspaceID: ws.ID, Title: "Raise sales", Priority: "high", Status: domain.TaskTodo, CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{domain.TaskInProgress, domain.TaskDone} {
		if err := tasks.SetStatus(ctx, ws.ID, task.ID, st, d(12, 10)); err != nil {
			t.Fatal(err)
		}
	}
	after := progress(ws.ID)
	if after[0].Actual != before[0].Actual || after[0].Percent != before[0].Percent || after[0].Target.TargetCents != 100000 {
		t.Fatalf("a task changed the target view: %+v -> %+v", before[0], after[0])
	}

	// Another workspace sees nothing and cannot touch it.
	if got := progress(other.ID); len(got) != 0 {
		t.Fatalf("other workspace sees %+v", got)
	}
	if err := targets.Approve(ctx, other.ID, otherOwner.ID, saved.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("cross-workspace approve: %v", err)
	}
	if err := targets.Revise(ctx, other.ID, otherOwner.ID, saved.ID, "1", "", "x"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("cross-workspace revise: %v", err)
	}

	// Changing it is explicit: a member cannot, a reason is required, and the
	// old and new values are recorded.
	if err := targets.Revise(ctx, ws.ID, member.ID, saved.ID, "500", "", "why"); !errors.Is(err, repository.ErrTargetForbidden) {
		t.Fatalf("member revise: %v", err)
	}
	if err := targets.Revise(ctx, ws.ID, owner.ID, saved.ID, "500", "", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("revise without a reason: %v", err)
	}
	if err := targets.Revise(ctx, ws.ID, owner.ID, saved.ID, "1000", "200", "same"); !errors.Is(err, repository.ErrTargetUnchanged) {
		t.Fatalf("revise to the same values: %v", err)
	}
	if err := targets.Revise(ctx, ws.ID, owner.ID, saved.ID, "500", "100", "Slow week, lowering the goal"); err != nil {
		t.Fatal(err)
	}
	var oldT, newT int64
	var by int
	var reason string
	if err := pool.QueryRow(ctx, `SELECT old_target_cents, new_target_cents, changed_by, reason FROM workspace_target_changes
		WHERE target_id = $1 AND action = 'revised'`, saved.ID).Scan(&oldT, &newT, &by, &reason); err != nil ||
		oldT != 100000 || newT != 50000 || by != owner.ID || reason != "Slow week, lowering the goal" {
		t.Fatalf("revision record: %d %d %d %q, %v", oldT, newT, by, reason, err)
	}
	p = progress(ws.ID)
	if p[0].Target.Revisions != 1 || p[0].State != "reached" || p[0].Percent != 150 || p[0].GapCents != -25000 || !p[0].Target.Approved() {
		t.Fatalf("after revision: %+v", p[0])
	}

	// Period rollover: once the period is over, a target short of its goal is missed.
	if err := targets.Revise(ctx, ws.ID, owner.ID, saved.ID, "1000", "", "Back to the original goal"); err != nil {
		t.Fatal(err)
	}
	now = time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC)
	if p = progress(ws.ID); p[0].State != "missed" || p[0].Percent != 75 {
		t.Fatalf("after the period: %+v", p[0])
	}
}
