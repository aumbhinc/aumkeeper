package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFinancialReconciliationFulfilledSales(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	a := newWorkspace(t, ctx, pool, "finance-a@example.test")
	b := newWorkspace(t, ctx, pool, "finance-b@example.test")
	repos := New(pool)
	day := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	for _, ws := range []int{a.ID, b.ID} {
		customer, err := NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws, Company: "Fixture", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		product, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws, SKU: "FIX", Name: "Fixture", Category: "Grocery", Unit: "each", Price: 10, Cost: 4, StockQuantity: 100, Status: domain.ProductStatusActive}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		for i, status := range []string{"fulfilled", "open", "cancelled"} {
			var id int
			err := pool.QueryRow(ctx, "INSERT INTO orders (workspace_id,number,customer_id,order_date,status,subtotal,discount,total,tax) VALUES ($1,$2,$3,$4,$5,24,4,22,2) RETURNING id", ws, i+1, customer.ID, day, status).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, "INSERT INTO order_items (order_id,product_id,sku,name,quantity,unit_price,discount,line_total,unit_cost_snapshot,pack_units) VALUES ($1,$2,'FIX','Fixture',2,15,6,24,4,1)", id, product.ID); err != nil {
				t.Fatal(err)
			}
			if status == domain.OrderStatusFulfilled {
				invoices := NewInvoiceRepository(repos)
				invoice, err := invoices.Create(ctx, ws, id, day, day)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := invoices.AddPayment(ctx, ws, invoice.ID, domain.InvoicePayment{PaidOn: day, Method: domain.PayCash, Amount: 7}, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	r := &dashboardRepository{repos: repos}
	business, err := r.Business(ctx, a.ID, day, day.AddDate(0, 0, -14), day.AddDate(0, -1, -14), day.AddDate(0, -1, 0))
	if err != nil {
		t.Fatal(err)
	}
	profit, err := r.Profit(ctx, a.ID, day, day)
	if err != nil {
		t.Fatal(err)
	}
	gross, ok := profit.GrossProfit()
	if len(business.Last7) != 7 || business.Last7[6].Amount != 20 {
		t.Fatalf("daily sales: %+v", business.Last7)
	}
	if business.SalesToday != 20 || business.SalesMonth != 20 || business.OrdersToday != 1 || business.OpenOrders != 1 || business.CollectedToday != 7 || business.Owed != 15 || profit.RevenueCents != 2000 || gross != 1200 || !ok {
		t.Fatalf("business=%+v profit=%+v gross=%d known=%v", business, profit, gross, ok)
	}
	report, err := NewReportRepository(repos).Executive(ctx, a.ID, day, day, day, day, day.AddDate(0, 0, 1))
	if err != nil || report.Sales != 20 || report.Collected != 7 || report.Invoiced != 22 || report.Outstanding != 15 {
		t.Fatalf("partial collections report %+v: %v", report, err)
	}
	entries, err := NewLedgerRepository(repos).List(ctx, a.ID, day, day)
	if err != nil || len(entries) != 1 || entries[0].Amount != 7 || entries[0].Kind != domain.LedgerIncome {
		t.Fatalf("partial collections ledger %+v: %v", entries, err)
	}

}

func TestFinancialReconciliationDiscountTaxSplitTenderAndReturn(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "reconciled@example.test")
	neighbor := newWorkspace(t, ctx, pool, "isolated@example.test")
	actor := domain.User{ID: ws.CreatedBy}
	repos := New(pool)
	orders := NewOrderRepository(repos)
	product := func(sku string, price, cost float64) domain.Product {
		t.Helper()
		p, err := NewProductRepository(repos).Create(ctx, domain.Product{
			WorkspaceID: ws.ID, SKU: sku, Name: sku, Unit: "each", Price: price, Cost: cost,
			StockQuantity: 20, Status: domain.ProductStatusActive,
		}, actor)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := product("ITEM-A", 10, 6), product("ITEM-B", 5, 2)
	sold := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	returned := sold.AddDate(0, 0, 1)
	if err := setTestRate(ctx, orders, ws.ID, 7); err != nil {
		t.Fatal(err)
	}
	o, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: sold, Status: domain.OrderStatusOpen, CreatedBy: actor,
		OrderDiscount: domain.Discount{Amount: 3},
		Items: []domain.OrderItem{
			{ProductID: a.ID, Quantity: 2, LineDiscount: domain.Discount{Amount: 2}},
			{ProductID: b.ID, Quantity: 1},
		},
	}, []domain.InvoicePayment{{Amount: 12, Method: domain.PayCash}, {Amount: 9.40, Method: domain.PayCard}}, actor.ID, sold)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE products SET cost = 99 WHERE id IN ($1, $2)", a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	o, err = orders.Get(ctx, ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if o.Subtotal != 23 || o.Discount != 3 || o.Tax != 1.40 || o.Total != 21.40 {
		t.Fatalf("sold pricing %+v", o)
	}
	r := domain.SaleReversal{
		Token: "partial-reversal", Date: returned, Kind: domain.SaleRefund, Reason: "Returned one item", Quote: true,
		Items: map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: 1, Restock: true}},
	}
	quote, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
	if err != nil || quote.NetCents != 782 || quote.TaxCents != 54 {
		t.Fatalf("return quote %+v: %v", quote, err)
	}
	r.Quote, r.Confirmation = false, quote.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r); err != nil {
		t.Fatal(err)
	}

	report := func(workspace int, from, to time.Time) domain.ExecutiveSummary {
		t.Helper()
		s, err := NewReportRepository(repos).Executive(ctx, workspace, from, to, to, from, to.AddDate(0, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := report(ws.ID, sold, returned)
	if s.Orders != 1 || s.Sales != 12.18 || s.SalesTax != .86 || s.Collected != 13.04 ||
		s.Invoiced != 21.40 || s.Outstanding != 0 || !s.GrossProfitKnown || s.GrossProfit != 4.18 {
		t.Fatalf("combined report %+v", s)
	}
	if len(s.TopProducts) != 2 || s.TopProducts[0] != (domain.RankedAmount{Name: "ITEM-A", Quantity: 1, Amount: 7.83}) ||
		s.TopProducts[1] != (domain.RankedAmount{Name: "ITEM-B", Quantity: 1, Amount: 4.35}) ||
		len(s.TopCustomers) != 1 || s.TopCustomers[0].Amount != 12.18 {
		t.Fatalf("discount and reversal allocations: products %+v, customers %+v", s.TopProducts, s.TopCustomers)
	}
	negative := report(ws.ID, returned, returned)
	if negative.Orders != 0 || negative.DailySales[0].Amount != -7.82 || negative.Sales != -7.82 ||
		negative.SalesTax != -.54 || negative.Collected != -8.36 || negative.GrossProfit != -1.82 {
		t.Fatalf("return date %+v", negative)
	}
	if isolated := report(neighbor.ID, sold, returned); isolated.Sales != 0 || isolated.Collected != 0 || len(isolated.TopProducts) != 0 {
		t.Fatalf("neighbor report leaked data: %+v", isolated)
	}
	var stock int
	if err := pool.QueryRow(ctx, "SELECT stock_quantity FROM products WHERE id = $1", a.ID).Scan(&stock); err != nil || stock != 19 {
		t.Fatalf("restocked quantity %d: %v", stock, err)
	}
	dashboard, err := NewDashboardRepository(repos).Business(ctx, ws.ID, returned, sold,
		sold.AddDate(0, -1, 0), sold.AddDate(0, -1, 1))
	if err != nil || dashboard.SalesMonth != s.Sales || dashboard.CollectedMonth != s.Collected {
		t.Fatalf("dashboard %+v: %v", dashboard, err)
	}

	var revenue, tax, cash, card, cost int64
	if err := pool.QueryRow(ctx, `
		SELECT SUM(credit_cents-debit_cents) FILTER (WHERE code='4090'),
		       SUM(credit_cents-debit_cents) FILTER (WHERE code='2130'),
		       SUM(debit_cents-credit_cents) FILTER (WHERE code='1100'),
		       SUM(debit_cents-credit_cents) FILTER (WHERE code='1141'),
		       SUM(debit_cents-credit_cents) FILTER (WHERE code='5100')
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id=l.account_id AND a.workspace_id=l.workspace_id
		JOIN accounting_journals j ON j.id=l.journal_id AND j.workspace_id=l.workspace_id
		WHERE l.workspace_id=$1 AND j.posted`, ws.ID).Scan(&revenue, &tax, &cash, &card, &cost); err != nil {
		t.Fatal(err)
	}
	if revenue != 1218 || tax != 86 || cash != 364 || card != 940 || cost != 800 {
		t.Fatalf("journal balances: revenue %d, tax %d, cash %d, card %d, cost %d", revenue, tax, cash, card, cost)
	}

	payroll := NewPayrollRepository(repos)
	run, err := payroll.Create(ctx, domain.PayrollRun{WorkspaceID: ws.ID, PeriodStart: sold,
		PeriodEnd: sold.AddDate(0, 0, 6), TotalGross: 50}, actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	ledger := NewLedgerRepository(repos)
	assertLedger := func(paid bool) {
		t.Helper()
		entries, err := ledger.List(ctx, ws.ID, sold, returned)
		if err != nil {
			t.Fatal(err)
		}
		var collection, grossPayroll int64
		for _, entry := range entries {
			switch {
			case entry.PayrollRunID != 0:
				grossPayroll += domain.Cents(entry.Amount)
			case entry.Kind == domain.LedgerExpense:
				collection -= domain.Cents(entry.Amount)
			default:
				collection += domain.Cents(entry.Amount)
			}
		}
		wantPayroll := int64(0)
		if paid {
			wantPayroll = 5000
		}
		if collection != 1304 || grossPayroll != wantPayroll {
			t.Fatalf("ledger recorded %d in net collections and %d in gross payroll", collection, grossPayroll)
		}
	}
	assertLedger(false)
	if err := payroll.MarkPaid(ctx, ws.ID, run.ID, returned); err != nil {
		t.Fatal(err)
	}
	assertLedger(true)
	if afterPayroll := report(ws.ID, sold, returned); afterPayroll.GrossProfit != 4.18 {
		t.Fatalf("gross payroll changed gross profit: %+v", afterPayroll)
	}

	// The previous partial return was outside this one-day report. Its
	// quantity still contributes to the remaining penny of the allocation.
	lastReturnDay := returned.AddDate(0, 0, 1)
	r.Token, r.Date, r.Quote, r.Confirmation = "second-partial", lastReturnDay, true, ""
	second, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
	if err != nil || second.NetCents != 783 || second.TaxCents != 55 {
		t.Fatalf("second return quote %+v: %v", second, err)
	}
	r.Quote, r.Confirmation = false, second.Confirmation
	if _, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r); err != nil {
		t.Fatal(err)
	}
	secondReport := report(ws.ID, lastReturnDay, lastReturnDay)
	if len(secondReport.TopProducts) != 1 || secondReport.TopProducts[0].Amount != -7.83 || secondReport.Collected != -8.38 {
		t.Fatalf("later return rounding %+v", secondReport)
	}

	unknown := product("Uncosted", 1, 0)
	thirdDay := lastReturnDay.AddDate(0, 0, 1)
	if _, err := orders.CreateSale(ctx, domain.Order{
		WorkspaceID: ws.ID, WalkIn: true, OrderDate: thirdDay, Status: domain.OrderStatusOpen,
		Items: []domain.OrderItem{{ProductID: unknown.ID, Quantity: 1}},
	}, []domain.InvoicePayment{{Amount: 1.07, Method: domain.PayCash}}, actor.ID, thirdDay); err != nil {
		t.Fatal(err)
	}
	if missing := report(ws.ID, thirdDay, thirdDay); missing.GrossProfitKnown || missing.MissingSalesCosts != 1 || missing.Sales != 1 {
		t.Fatalf("missing cost must suppress profit without hiding sales: %+v", missing)
	}
}
