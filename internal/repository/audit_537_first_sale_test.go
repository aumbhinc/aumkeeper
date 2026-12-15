package repository

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// Workflow audit #537 (sign-up to first sale). A brand-new business makes its
// first cash sale at 11:30 pm on the 15th in its own time zone, which is
// already the 16th in UTC. A second business trades heavily at the same time.
// The first business's dashboard, report and books must show only its own sale
// ($18.00 net, $0.90 tax, $18.90 tendered), dated on the 15th. There is no
// sample or demo flag in the schema; sample records are excluded because none
// are ever written, which TestNewWorkspaceHasNoSeededData checks (see
// docs/audits/537-first-sale-trace.md). All records are synthetic.
func TestAudit537FirstSaleTotalsAreOwnAndDatedInBusinessZone(t *testing.T) {
	f := newPOSFixture(t, "audit537")
	ctx := context.Background()

	if err := NewWorkspaceDataStore(f.repos).SetTimeZone(ctx, f.ws.ID, f.actor.ID, "America/Chicago"); err != nil {
		t.Fatal(err)
	}
	loc, err := config.ParseBusinessLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	instant := time.Date(2026, 12, 16, 5, 30, 0, 0, time.UTC) // 11:30 pm on Dec 15 in Chicago
	today := config.BusinessDate(instant, loc)
	if today.Format(time.DateOnly) != "2026-12-15" {
		t.Fatalf("business date %s, want 2026-12-15", today.Format(time.DateOnly))
	}
	utcDay := config.BusinessDate(instant, time.UTC)

	// The other business is busy on both days; none of it may reach ws.
	if err := f.orders.SetTaxRate(ctx, f.other.ID, 10); err != nil {
		t.Fatal(err)
	}
	big := f.product(t, f.other, "BIG", 100, 40)
	for i, day := range []time.Time{today, utcDay} {
		_, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.other.ID, OrderDate: day, CreatedBy: domain.User{ID: f.other.CreatedBy}, Status: domain.OrderStatusOpen, WalkIn: true,
			ClientToken: fmt.Sprintf("audit537-other-%d", i), Items: []domain.OrderItem{{ProductID: big.ID, Quantity: 3}}},
			[]domain.InvoicePayment{{Amount: 330, Method: domain.PayCash}}, f.other.CreatedBy, day)
		if err != nil {
			t.Fatal(err)
		}
	}

	if err := f.orders.SetTaxRate(ctx, f.ws.ID, 5); err != nil {
		t.Fatal(err)
	}
	soap := f.product(t, f.ws, "SOAP", 9, 3.75)
	sale, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: today, CreatedBy: f.actor, Status: domain.OrderStatusOpen, WalkIn: true,
		ClientToken: "audit537-first", Items: []domain.OrderItem{{ProductID: soap.ID, Quantity: 2}}},
		[]domain.InvoicePayment{{Amount: 18.90, Method: domain.PayCash, Note: "Cash handed over $20.00, change $1.10"}}, f.actor.ID, today)
	if err != nil {
		t.Fatal(err)
	}

	// Receipt figures.
	got, err := f.orders.Get(ctx, f.ws.ID, sale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subtotal != 18 || got.Tax != 0.90 || got.Total != 18.90 || got.OrderDate.Format(time.DateOnly) != "2026-12-15" {
		t.Errorf("receipt: subtotal %v tax %v total %v on %s", got.Subtotal, got.Tax, got.Total, got.OrderDate.Format(time.DateOnly))
	}
	if p, err := NewProductRepository(f.repos).Get(ctx, f.ws.ID, soap.ID); err != nil || p.StockQuantity != 98 {
		t.Errorf("stock after first sale: %+v, %v (want 98)", p.StockQuantity, err)
	}

	near := func(a, b float64) bool { return math.Abs(a-b) < 0.005 }
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	prevStart, prevEnd := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	dash := NewDashboardRepository(f.repos)

	// Dashboard on the business's own day: only this sale.
	b, err := dash.Business(ctx, f.ws.ID, today, monthStart, prevStart, prevEnd)
	if err != nil {
		t.Fatal(err)
	}
	if !near(b.SalesToday, 18) || b.OrdersToday != 1 || !near(b.SalesMonth, 18) || b.OrdersMonth != 1 ||
		!near(b.CollectedToday, 18.90) || !near(b.CollectedMonth, 18.90) || !near(b.Owed, 0) {
		t.Errorf("dashboard on the 15th: %+v", b)
	}
	// The UTC calendar day is the 16th: a sale dated by UTC would be missed here.
	if b16, err := dash.Business(ctx, f.ws.ID, utcDay, monthStart, prevStart, prevEnd); err != nil {
		t.Fatal(err)
	} else if b16.SalesToday != 0 || b16.OrdersToday != 0 {
		t.Errorf("dashboard on the 16th should show no sale yet: %+v", b16)
	}
	counts, err := dash.Counts(ctx, f.ws.ID, today)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Orders != 1 || counts.Products != 1 || !counts.HasSale || counts.Customers != 0 {
		t.Errorf("counts: %+v", counts)
	}

	// Executive report for the month so far.
	start, end := config.BusinessDayStart(monthStart, loc), config.BusinessDayStart(today.AddDate(0, 0, 1), loc)
	s, err := NewReportRepository(f.repos).Executive(ctx, f.ws.ID, monthStart, today, today, start, end)
	if err != nil {
		t.Fatal(err)
	}
	if s.Orders != 1 || !near(s.Sales, 18) || !near(s.SalesTax, 0.90) || !near(s.Collected, 18.90) {
		t.Errorf("report: orders %d sales %v tax %v collected %v", s.Orders, s.Sales, s.SalesTax, s.Collected)
	}

	// Books: balanced, tax on its own line, cash equals what was kept.
	source := fmt.Sprintf("pos-sale:%d", sale.ID)
	bal := f.balances(t, f.ws.ID, source)
	if bal["1100"] != 1890 || bal["4090"] != 1800 || bal["2130"] != 90 {
		t.Errorf("journal balances %v", bal)
	}
	if d, c := f.sides(t, f.ws.ID, source); d != c || d == 0 {
		t.Errorf("journal sides %d / %d", d, c)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM accounting_journals WHERE workspace_id = $1 AND source_key LIKE 'pos-sale:%'`, f.ws.ID); n != 1 {
		t.Errorf("%d sale journals for the new business, want 1", n)
	}
}
