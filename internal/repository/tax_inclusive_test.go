package repository

// #1339: tax inside the price and tax added on top both reconcile to the
// paisa across the sale, its invoice, refunds, a void, the reports and the
// ledger, and changing the setting leaves earlier records as they were.

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

type taxFixture struct {
	*testing.T
	ctx      context.Context
	pool     *pgxpool.Pool
	repos    *Repositories
	orders   OrderRepository
	products ProductRepository
	ws       domain.Workspace
	actor    domain.User
	day      time.Time
	token    int
}

func newTaxFixture(t *testing.T) *taxFixture {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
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
	f := &taxFixture{T: t, ctx: ctx, pool: pool, repos: New(pool), day: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)}
	f.orders, f.products = NewOrderRepository(f.repos), NewProductRepository(f.repos)
	f.ws = newWorkspace(t, ctx, pool, "vat-owner@example.test")
	f.actor = domain.User{ID: f.ws.CreatedBy}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *taxFixture) set(rate float64, inclusive bool, name, number string) {
	f.Helper()
	if err := saveTestTax(f.ctx, f.repos, f.ws.ID, f.actor.ID, domain.TaxSettings{Name: name, Number: number,
		SaleTax: domain.SaleTax{Rate: rate, Inclusive: inclusive}}); err != nil {
		f.Fatal(err)
	}
}

func (f *taxFixture) product(sku string, price, cost float64) domain.Product {
	f.Helper()
	p, err := f.products.Create(f.ctx, domain.Product{WorkspaceID: f.ws.ID, SKU: sku, Name: sku, Unit: "each",
		Price: price, Cost: cost, StockQuantity: 100000, Status: domain.ProductStatusActive}, f.actor)
	if err != nil {
		f.Fatal(err)
	}
	return p
}

// sale rings up items at the counter, paid in cash.
func (f *taxFixture) sale(discount domain.Discount, exempt bool, items ...domain.OrderItem) domain.Order {
	f.Helper()
	o := domain.Order{WorkspaceID: f.ws.ID, WalkIn: true, OrderDate: f.day, Status: domain.OrderStatusOpen, CreatedBy: f.actor,
		OrderDiscount: discount, TaxExempt: exempt, Items: items}
	// The total is the server's to work out: ask with a wrong payment.
	_, err := f.orders.CreateSale(f.ctx, o, []domain.InvoicePayment{{Amount: 0.01, Method: domain.PayCash}}, f.actor.ID, f.day)
	total, ok := err.(*ErrPaymentTotal)
	if !ok {
		f.Fatalf("pricing the sale: %v", err)
	}
	made, err := f.orders.CreateSale(f.ctx, o, []domain.InvoicePayment{{Amount: total.Total, Method: domain.PayCash}}, f.actor.ID, f.day)
	if err != nil {
		f.Fatal(err)
	}
	made, err = f.orders.Get(f.ctx, f.ws.ID, made.ID)
	if err != nil {
		f.Fatal(err)
	}
	return made
}

func (f *taxFixture) reverse(o domain.Order, kind string, items map[int]domain.ReturnItem) domain.SaleReversal {
	f.Helper()
	f.token++
	r := domain.SaleReversal{Token: fmt.Sprintf("tax-%d", f.token), Kind: kind, Date: f.day, Reason: "Returned", Quote: true, Items: items}
	quote, err := f.orders.ReverseSale(f.ctx, f.ws.ID, o.ID, f.actor, r)
	if err != nil {
		f.Fatalf("quote %s of order %d: %v", kind, o.ID, err)
	}
	r.Quote, r.Confirmation = false, quote.Confirmation
	done, err := f.orders.ReverseSale(f.ctx, f.ws.ID, o.ID, f.actor, r)
	if err != nil {
		f.Fatal(err)
	}
	if done.NetCents < 0 || done.TaxCents < 0 {
		f.Fatalf("negative refund: %+v", done)
	}
	return done
}

// books are what each report says for the day, in cents.
type books struct{ net, tax, cost, collected int64 }

// check compares every place that states the day's money with want.
func (f *taxFixture) check(when string, want books) {
	f.Helper()
	ws, day := f.ws.ID, f.day
	report, err := NewReportRepository(f.repos).Executive(f.ctx, ws, day, day, day, day, day.AddDate(0, 0, 1))
	if err != nil {
		f.Fatal(err)
	}
	if domain.Cents(report.Sales) != want.net || domain.Cents(report.SalesTax) != want.tax || domain.Cents(report.Collected) != want.collected {
		f.Errorf("%s: executive net %.2f tax %.2f collected %.2f, want %+v", when, report.Sales, report.SalesTax, report.Collected, want)
	}
	if !report.GrossProfitKnown || domain.Cents(report.GrossProfit) != want.net-want.cost {
		f.Errorf("%s: gross profit %.2f (known %v), want %d without tax", when, report.GrossProfit, report.GrossProfitKnown, want.net-want.cost)
	}
	var top, page int64
	for _, p := range report.TopProducts {
		top += domain.Cents(p.Amount)
	}
	ids, err := f.pool.Query(f.ctx, `SELECT id FROM products WHERE workspace_id = $1`, ws)
	if err != nil {
		f.Fatal(err)
	}
	var products []int
	for ids.Next() {
		var id int
		if err := ids.Scan(&id); err != nil {
			f.Fatal(err)
		}
		products = append(products, id)
	}
	ids.Close()
	for _, id := range products {
		s, err := f.products.Sales(f.ctx, ws, id, day)
		if err != nil {
			f.Fatal(err)
		}
		page += s.RevenueCents
	}
	if top != want.net || page != want.net {
		f.Errorf("%s: top products %d, product pages %d, want %d", when, top, page, want.net)
	}
	dash, err := (&dashboardRepository{repos: f.repos}).Business(f.ctx, ws, day, day, day.AddDate(0, -1, 0), day.AddDate(0, 0, -1))
	if err != nil {
		f.Fatal(err)
	}
	if domain.Cents(dash.SalesToday) != want.net || domain.Cents(dash.CollectedToday) != want.collected {
		f.Errorf("%s: dashboard sales %.2f collected %.2f, want %+v", when, dash.SalesToday, dash.CollectedToday, want)
	}
	rows, err := AccountantSales(f.ctx, f.pool, ws, day, day, false)
	if err != nil {
		f.Fatal(err)
	}
	var net, tax int64
	for _, r := range rows {
		net, tax = net+r.NetCents, tax+r.TaxCents
		if r.Kind != "sale" {
			continue
		}
		wantTotal := r.SubtotalCents - r.DiscountCents
		if !r.TaxInclusive {
			wantTotal += r.TaxCents
		}
		if r.NetCents+r.TaxCents != wantTotal {
			f.Errorf("%s: export row does not add up: %+v", when, r)
		}
	}
	if net != want.net || tax != want.tax {
		f.Errorf("%s: accountant export net %d tax %d, want %+v", when, net, tax, want)
	}
	// The ledger: revenue, tax payable, cost of goods, and money in.
	ledger := map[string]int64{}
	lrows, err := f.pool.Query(f.ctx, `SELECT a.code, SUM(l.credit_cents - l.debit_cents)::bigint FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id JOIN accounting_journals j ON j.id = l.journal_id
		WHERE l.workspace_id = $1 AND j.posted GROUP BY a.code`, ws)
	if err != nil {
		f.Fatal(err)
	}
	for lrows.Next() {
		var code string
		var cents int64
		if err := lrows.Scan(&code, &cents); err != nil {
			f.Fatal(err)
		}
		ledger[code] = cents
	}
	lrows.Close()
	if ledger["4090"] != want.net || ledger["2130"] != want.tax || -ledger["5100"] != want.cost ||
		-(ledger["1100"]+ledger["1141"]+ledger["1150"]) != want.net+want.tax {
		f.Errorf("%s: ledger %v, want %+v", when, ledger, want)
	}
}

func TestTaxReconcilesInsideAndOnTop(t *testing.T) {
	for _, inclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("inclusive=%v", inclusive), func(t *testing.T) {
			f := newTaxFixture(t)
			f.set(13, inclusive, "", "301234567")
			rice, tea := f.product("RICE", 100, 40), f.product("TEA", 33.33, 10)

			// Rs 200 of rice and Rs 99.99 of tea less 10%.
			o := f.sale(domain.Discount{Percent: 10}, false,
				domain.OrderItem{ProductID: rice.ID, Quantity: 2}, domain.OrderItem{ProductID: tea.ID, Quantity: 3})
			charged := int64(29999 - 3000)
			total, tax := charged+3510, int64(3510) // 269.99 × 13% = 35.0987
			if inclusive {
				total, tax = charged, 3106 // 269.99 × 13/113 = 31.0608
			}
			if domain.Cents(o.Subtotal) != 29999 || domain.Cents(o.Discount) != 3000 ||
				domain.Cents(o.Total) != total || domain.Cents(o.Tax) != tax || o.TaxInclusive != inclusive || o.TaxName != "VAT" {
				t.Fatalf("sale: %+v", o)
			}
			invoices, err := NewInvoiceRepository(f.repos).List(f.ctx, f.ws.ID, 10)
			if err != nil || len(invoices) != 1 {
				t.Fatal(invoices, err)
			}
			inv := invoices[0]
			if domain.Cents(inv.Amount) != total || domain.Cents(inv.AmountPaid) != total || domain.Cents(inv.Order.Tax) != tax ||
				inv.Order.TaxInclusive != inclusive || inv.Tax.Number != "301234567" || inv.Tax.Label() != "VAT" {
				t.Errorf("invoice: %+v", inv)
			}
			cost := int64(2*4000 + 3*1000)
			f.check("sold", books{total - tax, tax, cost, total})

			// Every unit comes back on its own; the last one closes the sale.
			var net, back int64
			n := 0
			for _, it := range o.Items {
				for range it.Quantity {
					r := f.reverse(o, domain.SaleRefund, map[int]domain.ReturnItem{it.ID: {Quantity: 1, Restock: true}})
					net, back = net+r.NetCents, back+r.TaxCents
					cost -= domain.Cents(map[int]float64{rice.ID: 40, tea.ID: 10}[it.ProductID])
					f.check(fmt.Sprintf("after refund %d", n+1), books{total - tax - net, tax - back, cost, total - net - back})
					n++
				}
			}
			if net != total-tax || back != tax {
				t.Errorf("refunds add up to net %d tax %d, want %d and %d", net, back, total-tax, tax)
			}

			// A void gives everything back at once.
			v := f.sale(domain.Discount{Amount: 0.07}, false, domain.OrderItem{ProductID: tea.ID, Quantity: 7})
			r := f.reverse(v, domain.SaleVoid, nil)
			if r.TaxCents != domain.Cents(v.Tax) || r.NetCents+r.TaxCents != domain.Cents(v.Total) {
				t.Errorf("void returned %+v of %+v", r, v)
			}
			f.check("after the void", books{})

			// "No VAT on this sale": the price stays, and all of it is net.
			e := f.sale(domain.Discount{}, true, domain.OrderItem{ProductID: rice.ID, Quantity: 1})
			if domain.Cents(e.Total) != 10000 || e.Tax != 0 {
				t.Errorf("sale without tax: %+v", e)
			}
			f.check("without tax", books{10000, 0, 4000, 10000})
		})
	}
}

// With no discount, prices that include VAT are refunded as shown on the shelf.
func TestInclusiveRefundIsTheShelfPrice(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, true, "", "")
	p := f.product("SHAWL", 100, 40)
	o := f.sale(domain.Discount{}, false, domain.OrderItem{ProductID: p.ID, Quantity: 3})
	for i := range 3 {
		r := f.reverse(o, domain.SaleRefund, map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: 1}})
		if r.NetCents+r.TaxCents != 10000 {
			t.Errorf("refund %d: %d + %d, want 10000", i+1, r.NetCents, r.TaxCents)
		}
	}
}

// Random sales, priced both ways and returned in random pieces: the pieces
// add up to the sale, and every report agrees throughout.
func TestRandomRefundsAddUp(t *testing.T) {
	rnd := rand.New(rand.NewSource(1339))
	for _, inclusive := range []bool{false, true} {
		f := newTaxFixture(t)
		f.set(13, inclusive, "", "")
		var products []domain.Product
		for i := range 4 {
			products = append(products, f.product(fmt.Sprintf("P%d", i), float64(1+rnd.Intn(500000))/100, 0.01))
		}
		var want books
		for range 12 {
			var items []domain.OrderItem
			for _, p := range products[:1+rnd.Intn(4)] {
				items = append(items, domain.OrderItem{ProductID: p.ID, Quantity: 1 + rnd.Intn(5), LineDiscount: domain.Discount{Percent: float64(rnd.Intn(60))}})
			}
			o := f.sale(domain.Discount{Percent: float64(rnd.Intn(40))}, false, items...)
			total, tax := domain.Cents(o.Total), domain.Cents(o.Tax)
			want.net, want.tax, want.collected = want.net+total-tax, want.tax+tax, want.collected+total
			left := map[int]int{}
			for _, it := range o.Items {
				left[it.ID], want.cost = it.Quantity, want.cost+int64(it.Quantity)
			}
			whole := rnd.Intn(3) > 0 // most sales come back entirely
			var net, back int64
			for step := 0; len(left) > 0 && (whole || step < 1); step++ {
				piece := map[int]domain.ReturnItem{}
				for id, n := range left {
					if q := rnd.Intn(n + 1); q > 0 {
						piece[id] = domain.ReturnItem{Quantity: q, Restock: true}
						want.cost -= int64(q)
						if left[id] -= q; left[id] == 0 {
							delete(left, id)
						}
					}
				}
				if len(piece) == 0 {
					continue
				}
				r := f.reverse(o, domain.SaleRefund, piece)
				net, back = net+r.NetCents, back+r.TaxCents
			}
			if len(left) == 0 && (net != total-tax || back != tax) {
				t.Fatalf("inclusive %v: refunds of order %d add up to %d + %d, want %d + %d", inclusive, o.ID, net, back, total-tax, tax)
			}
			want.net, want.tax, want.collected = want.net-net, want.tax-back, want.collected-net-back
		}
		f.check(fmt.Sprintf("random, inclusive %v", inclusive), want)
	}
}

// An unpaid order invoiced on the invoice page posts net and tax the same way.
func TestInclusiveInvoiceIssueJournal(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, true, "", "")
	p := f.product("SHAWL", 113, 40)
	cust, err := NewCustomerRepository(f.repos).Create(f.ctx, domain.Customer{WorkspaceID: f.ws.ID, FirstName: "Asha", Status: "active", PriceLevel: "retail"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.orders.Create(f.ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: f.day, Status: domain.OrderStatusOpen, CreatedBy: f.actor,
		Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	inv, err := invoices.Create(f.ctx, f.ws.ID, o.ID, f.day, f.day)
	if err != nil || inv.Amount != 113 {
		t.Fatalf("invoice %+v: %v", inv, err)
	}
	accounts := func() (revenue, tax, owed int64) {
		t.Helper()
		if err := f.pool.QueryRow(f.ctx, `SELECT
			COALESCE(SUM(l.credit_cents - l.debit_cents) FILTER (WHERE a.code = '4090'), 0)::bigint,
			COALESCE(SUM(l.credit_cents - l.debit_cents) FILTER (WHERE a.code = '2130'), 0)::bigint,
			COALESCE(SUM(l.debit_cents - l.credit_cents) FILTER (WHERE a.code = '1150'), 0)::bigint
			FROM accounting_lines l JOIN accounting_accounts a ON a.id = l.account_id WHERE l.workspace_id = $1`, f.ws.ID).Scan(&revenue, &tax, &owed); err != nil {
			t.Fatal(err)
		}
		return
	}
	if r, x, owed := accounts(); r != 10000 || x != 1300 || owed != 11300 {
		t.Errorf("issue journal: revenue %d, tax %d, owed %d", r, x, owed)
	}
	st, err := CustomerStatement(f.ctx, f.pool, f.ws.ID, cust.ID, f.day, f.day)
	if err != nil || len(st.Lines) != 1 || st.Lines[0].Cents != 11300 {
		t.Errorf("statement %+v: %v", st, err)
	}
	if err := invoices.SetStatus(f.ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, f.day); err != nil {
		t.Fatal(err)
	}
	if r, x, owed := accounts(); r != 0 || x != 0 || owed != 0 {
		t.Errorf("after voiding: revenue %d, tax %d, owed %d", r, x, owed)
	}
}

// Changing the rate, the name, the number or whether prices include tax
// never alters a sale or an invoice that already exists.
func TestTaxSettingsLeaveOldRecordsAlone(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, false, "", "111")
	p := f.product("SHAWL", 100, 40)
	item := domain.OrderItem{ProductID: p.ID, Quantity: 1}
	added := f.sale(domain.Discount{}, false, item)
	// As an earlier release would have left it: neither recorded.
	old := f.sale(domain.Discount{}, false, item)
	for _, q := range []string{`UPDATE orders SET tax_name = NULL WHERE id = $1`, `UPDATE invoices SET seller_tax_number = NULL WHERE order_id = $1`} {
		if _, err := f.pool.Exec(f.ctx, q, old.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.set(5, true, "Value added tax", "222")
	inside := f.sale(domain.Discount{}, false, item)
	f.set(0, false, "Levy", "")

	invoices, err := NewInvoiceRepository(f.repos).List(f.ctx, f.ws.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	number := map[int]string{}
	for _, inv := range invoices {
		number[inv.OrderID] = inv.Tax.Number
		if inv.Tax.Label() != inv.Order.TaxName {
			t.Errorf("invoice says %q, its order %q", inv.Tax.Label(), inv.Order.TaxName)
		}
	}
	for _, tc := range []struct {
		order        domain.Order
		name, number string
		total, tax   float64
		inclusive    bool
	}{
		{added, "VAT", "111", 113, 13, false},
		{old, "VAT", "111", 113, 13, false},
		{inside, "Value added tax", "222", 100, 4.76, true},
	} {
		got, err := f.orders.Get(f.ctx, f.ws.ID, tc.order.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.TaxName != tc.name || got.Total != tc.total || got.Tax != tc.tax || got.TaxInclusive != tc.inclusive ||
			number[got.ID] != tc.number || got.SellerTaxNumber != tc.number {
			t.Errorf("order %d now reads %q %v tax %v inclusive %v number %q, want %+v", got.ID, got.TaxName, got.Total, got.Tax, got.TaxInclusive, number[got.ID], tc)
		}
	}
	// A refund follows how the sale was priced, not the setting now.
	r := f.reverse(inside, domain.SaleRefund, map[int]domain.ReturnItem{inside.Items[0].ID: {Quantity: 1}})
	if r.NetCents != 9524 || r.TaxCents != 476 {
		t.Errorf("refund of the old sale: %+v", r)
	}
}

// Cancelling an order locks the order and then, through the rows it writes,
// the workspace. Saving tax settings locks them the other way round, to
// write the old tax name onto older orders, so the two must not deadlock.
func TestSavingTaxSettingsDuringACancelDoesNotDeadlock(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, false, "", "111")
	p := f.product("SHAWL", 100, 40)
	c, err := NewCustomerRepository(f.repos).Create(f.ctx, domain.Customer{WorkspaceID: f.ws.ID, FirstName: "Asha", LastName: "Shrestha", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.orders.Create(f.ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: c.ID, OrderDate: f.day,
		Status: domain.OrderStatusOpen, CreatedBy: f.actor, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	// As an earlier release would have left it.
	if _, err := f.pool.Exec(f.ctx, `UPDATE orders SET tax_name = NULL WHERE id = $1`, o.ID); err != nil {
		t.Fatal(err)
	}
	// Holding the product stops the cancel after it has locked the order and
	// before it writes anything that points at the workspace.
	hold, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(f.ctx)
	if _, err := hold.Exec(f.ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE`, p.ID); err != nil {
		t.Fatal(err)
	}
	waiting := func(n int) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			var got int
			if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got >= n {
				return
			}
		}
		t.Fatalf("never saw %d transactions waiting", n)
	}
	finance := NewFinanceRepository(f.repos)
	next, err := finance.Get(f.ctx, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	next.Name, next.Number = "Value added tax", "222"
	cancelled, saved := make(chan error, 1), make(chan error, 1)
	go func() { cancelled <- f.orders.SetStatus(f.ctx, f.ws.ID, o.ID, domain.OrderStatusCancelled) }()
	waiting(1)
	go func() {
		saved <- finance.Save(f.ctx, f.ws.ID, f.actor.ID, next)
	}()
	waiting(2)
	if err := hold.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-cancelled; err != nil {
		t.Errorf("cancel: %v", err)
	}
	if err := <-saved; err != nil {
		t.Errorf("save tax settings: %v", err)
	}
	got, err := f.orders.Get(f.ctx, f.ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.OrderStatusCancelled || got.TaxName != "VAT" {
		t.Errorf("order reads status %q, tax name %q; want cancelled, VAT", got.Status, got.TaxName)
	}
}
