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

// Run both commands from the same snapshot, using distinct request tokens.
func registerRace(run func(string) error) (error, error) {
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, token := range []string{"register-a", "register-b"} {
		go func() { <-start; results <- run(token) }()
	}
	close(start)
	a, b := <-results, <-results
	if b == nil {
		return b, a
	}
	return a, b
}

func TestRegisterAudit(t *testing.T) {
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
	repos := New(pool)
	orders := NewOrderRepository(repos)
	drawers := NewCashDrawerStore(repos)
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, scenario := range []string{"cash", "card", "returns", "close"} {
		t.Run(scenario, func(t *testing.T) {
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			ws := newWorkspace(t, ctx, pool, scenario+"@example.test")
			actor := domain.User{ID: ws.CreatedBy}
			qty, stock := 2, 3
			price := 18.90
			discount := 2.0
			if scenario == "close" {
				qty, stock, price, discount = 8, 12, 80, 0
			} else {
				check(setTestRate(ctx, orders, ws.ID, 5))
			}
			p, err := NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws.ID, SKU: "TEST", Name: "Fixture", Unit: "each", Price: 10, Cost: 6, StockQuantity: stock, Status: domain.ProductStatusActive}, actor)
			check(err)
			assertStock := func(want int) {
				t.Helper()
				var n int
				check(pool.QueryRow(ctx, "SELECT stock_quantity FROM products WHERE id=$1", p.ID).Scan(&n))
				if n != want {
					t.Fatalf("stock %d, want %d", n, want)
				}
			}
			read := func(date time.Time) domain.CashDrawer {
				t.Helper()
				d, err := drawers.Read(ctx, ws.ID, date)
				check(err)
				return d
			}
			customerID := 0
			if scenario == "returns" {
				customer, err := NewCustomerRepository(repos).Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "Test buyer", Status: "active"})
				check(err)
				customerID = customer.ID
			}
			sale := func(date time.Time, token, method string, n int, off, paid float64) (domain.Order, error) {
				return orders.CreateSale(ctx, domain.Order{WorkspaceID: ws.ID, WalkIn: customerID == 0, CustomerID: customerID,
					ClientToken: token, OrderDate: date, CreatedBy: actor, Status: domain.OrderStatusOpen,
					OrderDiscount: domain.Discount{Amount: off}, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: n}},
				}, []domain.InvoicePayment{{Amount: paid, Method: method}}, actor.ID, date)
			}
			ledger := func(date time.Time, want int64) {
				t.Helper()
				rows, err := NewLedgerRepository(repos).List(ctx, ws.ID, date, date)
				check(err)
				var total int64
				for _, row := range rows {
					if row.Kind == domain.LedgerIncome {
						total += domain.Cents(row.Amount)
					} else {
						total -= domain.Cents(row.Amount)
					}
				}
				if total != want {
					t.Fatalf("ledger on %v = %d, want %d", date, total, want)
				}
			}
			method := domain.PayCash
			if scenario == "card" {
				method = domain.PayCard
			}
			if scenario == "close" {
				check(drawers.Record(ctx, ws.ID, actor.ID, day, domain.DrawerAction{Kind: "open", Token: "open", Cents: 10000}))
			}
			_, err = sale(day, "abandoned", method, qty, discount, price-1)
			var mismatch *ErrPaymentTotal
			if !errors.As(err, &mismatch) {
				t.Fatalf("incomplete payment: %v", err)
			}
			assertStock(stock)
			placed, err := sale(day, "original", method, qty, discount, price)
			check(err)
			_, err = sale(day, "original", method, qty, discount, price)
			var replay *ErrAlreadyPlaced
			if !errors.As(err, &replay) || replay.ID != placed.ID {
				t.Fatalf("lost response retry: %v", err)
			}
			o, err := orders.Get(ctx, ws.ID, placed.ID)
			check(err)
			if o.InvoiceID == 0 || o.InvoiceID != placed.InvoiceID || len(o.Payments) != 1 || o.Payments[0].Amount != price || o.Payments[0].Method != method || o.Total != price {
				t.Fatalf("receipt %+v", o)
			}
			assertStock(stock - qty)
			ledger(day, domain.Cents(price))
			var journals, imbalanced int
			check(pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE balance<>0) FROM (
 SELECT journal_id,sum(debit_cents-credit_cents) balance FROM accounting_lines WHERE workspace_id=$1 GROUP BY journal_id) j`, ws.ID).Scan(&journals, &imbalanced))
			if imbalanced != 0 {
				t.Fatal("unbalanced checkout journal")
			}
			t.Logf("journals at checkout: %d", journals)
			if scenario != "close" {
				if o.Subtotal != 20 || o.Discount != 2 || o.Tax != .90 {
					t.Fatalf("pricing %+v", o)
				}
				d := read(day)
				cash, card := int64(1890), int64(0)
				if method == domain.PayCard {
					cash, card = card, cash
				}
				if d.Tenders[0].Expected != cash || d.Tenders[1].Expected != card {
					t.Fatalf("drawer %+v", d)
				}
				dash := &dashboardRepository{repos: repos}
				profit, err := dash.Profit(ctx, ws.ID, day, day)
				check(err)
				if profit.RevenueCents != 1800 || profit.KnownCostCents != 1200 {
					t.Fatalf("profit %+v", profit)
				}
				if scenario != "returns" {
					a, b := registerRace(func(token string) error { _, err := sale(day, token, method, 1, 0, 10.50); return err })
					var short *ErrInsufficientStock
					if a != nil || !errors.As(b, &short) {
						t.Fatalf("final unit: %v / %v", a, b)
					}
					assertStock(0)
					business, err := dash.Business(ctx, ws.ID, day, day, day.AddDate(0, -1, 0), day.AddDate(0, 0, -1))
					check(err)
					if business.OrdersToday != 2 || business.SalesToday != 28 || business.CollectedToday != 29.40 {
						t.Fatalf("refresh %+v", business)
					}
					return
				}
				_, err = pool.Exec(ctx, "UPDATE products SET price=99,cost=42 WHERE id=$1", p.ID)
				check(err)
			} else {
				_, err = sale(day, "card", domain.PayCard, 3, 0, 30)
				check(err)
			}
			refund := func(date time.Time, token, reason string, restock bool, want int64) domain.SaleReversal {
				t.Helper()
				r := domain.SaleReversal{Date: date, Token: token, Reason: reason, Kind: domain.SaleRefund, Quote: true, Items: map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: 1, Restock: restock}}}
				q, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
				check(err)
				if q.NetCents+q.TaxCents != want || q.NetCents != 1000-domain.Cents(discount)/int64(qty) || len(q.Tenders) != 1 || q.Tenders[0].PaymentID != o.Payments[0].ID || q.Tenders[0].Cents != want {
					t.Fatalf("quote %+v", q)
				}
				r.Quote, r.Confirmation = false, q.Confirmation
				return r
			}
			r := refund(day, "first", "sellable", true, domain.Cents(price)/int64(qty))
			first, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
			check(err)
			again, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, r)
			check(err)
			if first.ID == 0 || first.ID != again.ID {
				t.Fatal("refund retry changed ID")
			}
			next := day.AddDate(0, 0, 1)
			if scenario == "returns" {
				assertStock(2)
				quotes := map[string]domain.SaleReversal{}
				for _, token := range []string{"register-a", "register-b"} {
					quotes[token] = refund(next, token, "damaged", false, 945)
				}
				a, b := registerRace(func(token string) error {
					req := quotes[token]
					_, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, req)
					return err
				})
				if a != nil || !errors.Is(b, ErrInvalidReversal) {
					t.Fatalf("last refund: %v / %v", a, b)
				}
				assertStock(2)
				ledger(day, 945)
				ledger(next, -945)
				history, err := orders.Get(ctx, ws.ID, o.ID)
				check(err)
				if len(history.Reversals) != 2 || history.Items[0].Reversed != 2 || history.Items[0].UnitPrice != 10 || read(day).Tenders[0].Refunds != 945 || read(next).Tenders[0].Refunds != 945 {
					t.Fatalf("refund history %+v", history)
				}
				activity, err := NewCustomerRepository(repos).Activity(ctx, ws.ID, 5)
				check(err)
				buyer := activity[customerID]
				if len(buyer.RecentOrders) != 1 || buyer.RecentOrders[0].ID != o.ID || buyer.Unpaid != 0 {
					t.Fatalf("customer history %+v", buyer)
				}
				t.Logf("customer sales after full return: %.2f", buyer.Sales)
				var matched int
				check(pool.QueryRow(ctx, `SELECT count(*) FROM sale_reversals r JOIN sale_reversal_items i ON i.reversal_id=r.id
 WHERE r.order_id=$1 AND ((r.reason='sellable' AND i.restocked AND i.cost_cents=600)
 OR (r.reason='damaged' AND NOT i.restocked AND i.cost_cents=0))`, o.ID).Scan(&matched))
				if matched != 2 {
					t.Fatal("missing disposition, original cost or reason")
				}
				profit, err := (&dashboardRepository{repos: repos}).Profit(ctx, ws.ID, day, next)
				check(err)
				if profit.RevenueCents != 0 || profit.KnownCostCents != 600 {
					t.Fatalf("damaged cost %+v", profit)
				}
				return
			}
			record := func(action domain.DrawerAction) error { return drawers.Record(ctx, ws.ID, actor.ID, day, action) }
			check(record(domain.DrawerAction{Kind: "paid_out", Token: "out", Cents: 500, Note: "Courier"}))
			d := read(day)
			if d.Tenders[0].Expected != 16500 || d.Tenders[1].Expected != 3000 {
				t.Fatalf("expected %+v", d)
			}
			closeDay := domain.DrawerAction{Kind: "close", Token: "close", Review: d.Review, Counted: map[string]int64{domain.PayCash: 16300, domain.PayCard: 3000}}
			if err := record(closeDay); !errors.Is(err, ErrDrawerNote) {
				t.Fatalf("unexplained shortage: %v", err)
			}
			closeDay.Note = "Two dollars short"
			a, b := registerRace(func(token string) error { req := closeDay; req.Token = token; return record(req) })
			if a != nil || !errors.Is(b, ErrDrawerClosed) {
				t.Fatalf("close: %v / %v", a, b)
			}
			ledger(day, 10000)
			saved := read(day)
			if saved.ClosedBy != "close@example.test" || saved.ClosedAt.IsZero() || saved.Note != closeDay.Note || saved.Tenders[0].Counted != 16300 {
				t.Fatalf("close record %+v", saved)
			}
			if _, err := sale(day, "late", domain.PayCash, 1, 0, 10); !errors.Is(err, ErrDrawerClosed) {
				t.Fatalf("late sale: %v", err)
			}
			check(drawers.Record(ctx, ws.ID, actor.ID, next, domain.DrawerAction{Kind: "open", Token: "next", Cents: 16300}))
			_, err = sale(next, "midnight", domain.PayCash, 1, 0, 10)
			check(err)
			ledger(next, 1000)
			if read(next).Tenders[0].Expected != 17300 || read(day).Tenders[0].Expected != 16500 {
				t.Fatal("business day leak")
			}
		})
	}
}
