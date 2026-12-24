package repository

// #1536: products taxed at different rates, zero-rated and exempt, reconcile
// to the cent on every line, refund, report and in the ledger; and a
// business without categories is as it was.

import (
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"

	"github.com/jackc/pgx/v5/pgconn"
)

// category adds a tax category and returns it as listed.
func (f *taxFixture) category(name, kind string, rate float64) domain.TaxCategory {
	f.Helper()
	finance := NewFinanceRepository(f.repos)
	if err := finance.SaveTaxCategory(f.ctx, f.ws.ID, f.actor.ID, "", domain.TaxCategory{Name: name, Kind: kind, Rate: rate}); err != nil {
		f.Fatal(err)
	}
	return f.findCategory(name)
}

func (f *taxFixture) findCategory(name string) domain.TaxCategory {
	f.Helper()
	list, err := NewFinanceRepository(f.repos).TaxCategories(f.ctx, f.ws.ID)
	if err != nil {
		f.Fatal(err)
	}
	for _, c := range list {
		if c.Name == name {
			return c
		}
	}
	f.Fatalf("no category %q in %+v", name, list)
	return domain.TaxCategory{}
}

func (f *taxFixture) assign(p domain.Product, c domain.TaxCategory) domain.Product {
	f.Helper()
	now, err := f.products.Get(f.ctx, f.ws.ID, p.ID)
	if err != nil {
		f.Fatal(err)
	}
	now.TaxCategoryID = c.ID
	if _, err := f.products.Update(f.ctx, now, now.UpdatedAt, f.actor, []string{"Tax"}); err != nil {
		f.Fatal(err)
	}
	if now, err = f.products.Get(f.ctx, f.ws.ID, p.ID); err != nil {
		f.Fatal(err)
	}
	return now
}

func (f *taxFixture) taxReport() TaxReport {
	f.Helper()
	r, err := TaxByRate(f.ctx, f.pool, f.ws.ID, f.day, f.day)
	if err != nil {
		f.Fatal(err)
	}
	var ledger int64
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(SUM(l.credit_cents - l.debit_cents), 0)::bigint FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id JOIN accounting_journals j ON j.id = l.journal_id
		WHERE l.workspace_id = $1 AND a.code = '2130' AND j.posted`, f.ws.ID).Scan(&ledger); err != nil {
		f.Fatal(err)
	}
	if !r.Balanced() || r.LedgerCents != ledger || r.OtherCents != 0 {
		f.Errorf("tax by rate %d (balanced %v, other %d), account 2130 holds %d", r.Tax(), r.Balanced(), r.OtherCents, ledger)
	}
	return r
}

func TestTaxCategoriesReconcileEverywhere(t *testing.T) {
	for _, inclusive := range []bool{false, true} {
		f := newTaxFixture(t)
		f.set(13, inclusive, "", "")
		reduced, zero, exempt := f.category("Reduced", domain.TaxTaxable, 5), f.category("Zero", domain.TaxZeroRated, 0), f.category("Exempt", domain.TaxExempt, 0)
		products := []domain.Product{f.product("SHAWL", 113.37, 40), f.product("BOOK", 9.99, 3), f.product("RICE", 0.07, 0.01), f.product("BUS", 21.49, 10), f.product("TEA", 3.33, 1)}
		f.assign(products[1], reduced)
		f.assign(products[2], zero)
		f.assign(products[3], exempt)

		r := rand.New(rand.NewSource(1536))
		var want books
		byRate := map[string]*domain.TaxAmount{} // by LineTax.Code
		count := func(tax domain.LineTax, net, x int64) {
			code := tax.Code()
			if byRate[code] == nil {
				byRate[code] = &domain.TaxAmount{}
			}
			byRate[code].Net += net
			byRate[code].TaxCents += x
		}
		for i := range 40 {
			var items []domain.OrderItem
			for _, n := range r.Perm(len(products))[:1+r.Intn(len(products))] {
				it := domain.OrderItem{ProductID: products[n].ID, Quantity: 1 + r.Intn(7)}
				if r.Intn(3) == 0 {
					it.LineDiscount.Percent = float64(r.Intn(100))
				}
				items = append(items, it)
			}
			var disc domain.Discount
			if r.Intn(2) == 0 {
				disc.Percent = float64(r.Intn(1000)) / 10
			}
			o := f.sale(disc, r.Intn(8) == 0, items...)
			var net, tax int64
			for _, it := range o.Items {
				if !it.Sold.Taxed {
					t.Fatalf("line without its tax: %+v", it)
				}
				net, tax = net+it.Sold.Net, tax+it.Sold.TaxCents
				count(it.Sold.LineTax, it.Sold.Net, it.Sold.TaxCents)
				p := products[slices.IndexFunc(products, func(p domain.Product) bool { return p.ID == it.ProductID })]
				want.cost += domain.Cents(p.Cost) * int64(it.Quantity)
			}
			if tax != domain.Cents(o.Tax) || net+tax != domain.Cents(o.Total) {
				t.Fatalf("sale %d: lines hold %d + %d, order %+v", i, net, tax, o)
			}
			want.net, want.tax, want.collected = want.net+net, want.tax+tax, want.collected+net+tax

			back := func(rev domain.SaleReversal, items map[int]domain.ReturnItem) {
				want.net, want.tax, want.collected = want.net-rev.NetCents, want.tax-rev.TaxCents, want.collected-rev.NetCents-rev.TaxCents
				for _, it := range o.Items {
					sel, ok := items[it.ID]
					if !ok {
						continue
					}
					var n, x int64
					if err := f.pool.QueryRow(f.ctx, `SELECT net_cents, tax_cents FROM sale_reversal_items WHERE reversal_id = $1 AND item_id = $2`, rev.ID, it.ID).Scan(&n, &x); err != nil {
						t.Fatal(err)
					}
					count(it.Sold.LineTax, -n, -x)
					if sel.Restock {
						p := products[slices.IndexFunc(products, func(p domain.Product) bool { return p.ID == it.ProductID })]
						want.cost -= domain.Cents(p.Cost) * int64(sel.Quantity)
					}
				}
			}
			switch r.Intn(4) {
			case 0: // the whole sale, one random part at a time
				left := map[int]int{}
				for _, it := range o.Items {
					left[it.ID] = it.Quantity
				}
				var n, x int64
				for len(left) > 0 {
					sel := map[int]domain.ReturnItem{}
					for _, it := range o.Items {
						if q := left[it.ID]; q > 0 && (len(sel) == 0 || r.Intn(2) == 0) {
							q = 1 + r.Intn(q)
							sel[it.ID] = domain.ReturnItem{Quantity: q, Restock: true}
							if left[it.ID] -= q; left[it.ID] == 0 {
								delete(left, it.ID)
							}
						}
					}
					rev := f.reverse(o, domain.SaleRefund, sel)
					back(rev, sel)
					n, x = n+rev.NetCents, x+rev.TaxCents
				}
				if n != net || x != tax {
					t.Fatalf("sale %d: refunds return %d + %d of %d + %d", i, n, x, net, tax)
				}
				// Line by line too.
				rows, err := f.pool.Query(f.ctx, `SELECT i.id, i.net_cents = SUM(ri.net_cents) AND i.tax_cents = SUM(ri.tax_cents)
					FROM order_items i JOIN sale_reversal_items ri ON ri.item_id = i.id WHERE i.order_id = $1 GROUP BY i.id`, o.ID)
				if err != nil {
					t.Fatal(err)
				}
				for rows.Next() {
					var id int
					var same bool
					if err := rows.Scan(&id, &same); err != nil || !same {
						t.Fatalf("line %d was not refunded exactly (%v)", id, err)
					}
				}
				rows.Close()
			case 1:
				all := map[int]domain.ReturnItem{}
				for _, it := range o.Items {
					all[it.ID] = domain.ReturnItem{Quantity: it.Quantity, Restock: true}
				}
				back(f.reverse(o, domain.SaleVoid, nil), all)
			}
		}
		f.check("after sales and refunds", want)

		// An invoice counts when it is issued, and not once it is void.
		cust, err := NewCustomerRepository(f.repos).Create(f.ctx, domain.Customer{WorkspaceID: f.ws.ID, FirstName: "Asha", Status: "active", PriceLevel: "retail"})
		if err != nil {
			t.Fatal(err)
		}
		for _, void := range []bool{false, true} {
			o, err := f.orders.Create(f.ctx, domain.Order{WorkspaceID: f.ws.ID, CustomerID: cust.ID, OrderDate: f.day, Status: domain.OrderStatusOpen, CreatedBy: f.actor,
				Items: []domain.OrderItem{{ProductID: products[0].ID, Quantity: 1}, {ProductID: products[1].ID, Quantity: 3}, {ProductID: products[3].ID, Quantity: 1}}})
			if err != nil {
				t.Fatal(err)
			}
			inv, err := NewInvoiceRepository(f.repos).Create(f.ctx, f.ws.ID, o.ID, f.day, f.day)
			if err != nil {
				t.Fatal(err)
			}
			if !void {
				for _, it := range o.Items {
					count(it.Sold.LineTax, it.Sold.Net, it.Sold.TaxCents)
				}
				f.taxReport()
			} else if err := NewInvoiceRepository(f.repos).SetStatus(f.ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, f.day); err != nil {
				t.Fatal(err)
			}
		}
		report := f.taxReport()
		for _, got := range report.Rates {
			w := byRate[got.Code()]
			if w == nil || got.Net != w.Net || got.TaxCents != w.TaxCents {
				t.Errorf("inclusive %v, %s: report %+v, lines say %+v", inclusive, got.Code(), got.TaxAmount, w)
			}
			if got.SoldNet-got.ReturnedNet != got.Net || got.SoldTax-got.ReturnedTax != got.TaxCents {
				t.Errorf("%s: sold less returned is not what is left: %+v", got.Code(), got)
			}
		}
		if len(report.Rates) != len(byRate) || len(byRate) != 5 { // 13%, 5%, no-tax sales, zero, exempt
			t.Errorf("rates: %d in the report, %d sold", len(report.Rates), len(byRate))
		}
	}
}

// A line that doesn't say how it was taxed (sold before this, or by the
// previous release during a deploy) reads at the order's single rate, and
// every figure and refund is what the kept lines give.
func TestOrdersWithoutLineTaxReadTheSame(t *testing.T) {
	for _, inclusive := range []bool{false, true} {
		f := newTaxFixture(t)
		f.set(8.25, inclusive, "", "")
		a, b := f.product("A", 19.99, 7), f.product("B", 3.33, 1)
		r := rand.New(rand.NewSource(7))
		var orders []domain.Order
		for range 12 {
			orders = append(orders, f.sale(domain.Discount{Percent: float64(r.Intn(400)) / 10}, false,
				domain.OrderItem{ProductID: a.ID, Quantity: 1 + r.Intn(5)}, domain.OrderItem{ProductID: b.ID, Quantity: 2 + r.Intn(5)}))
		}
		f.reverse(orders[0], domain.SaleRefund, map[int]domain.ReturnItem{orders[0].Items[1].ID: {Quantity: 1, Restock: true}})
		quotes := func() (out []int64) {
			for i, o := range orders[1:] {
				q, err := f.orders.ReverseSale(f.ctx, f.ws.ID, o.ID, f.actor, domain.SaleReversal{Token: "q", Kind: domain.SaleRefund, Date: f.day, Reason: "x", Quote: true,
					Items: map[int]domain.ReturnItem{o.Items[i%2].ID: {Quantity: 1}}})
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, q.NetCents, q.TaxCents)
			}
			for _, id := range []int{a.ID, b.ID} {
				s, err := f.products.Sales(f.ctx, f.ws.ID, id, f.day)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, domain.Cents(s.Revenue), s.RevenueCents, s.ProfitCents)
			}
			rep := f.taxReport()
			for _, x := range rep.Rates {
				out = append(out, x.Net, x.TaxCents, x.ReturnedTax, domain.Cents(x.Rate))
			}
			e, err := NewReportRepository(f.repos).Executive(f.ctx, f.ws.ID, f.day, f.day, f.day, f.day, f.day.AddDate(0, 0, 1))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range e.TopProducts {
				out = append(out, domain.Cents(p.Amount))
			}
			return out
		}
		kept := quotes()
		for _, q := range []string{`UPDATE order_items SET tax_category = NULL, tax_kind = NULL, tax_rate = NULL, net_cents = NULL, tax_cents = NULL`,
			`UPDATE sale_reversal_items SET net_cents = NULL, tax_cents = NULL`} {
			if _, err := f.pool.Exec(f.ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if old := quotes(); !slices.Equal(old, kept) {
			t.Errorf("inclusive %v: without line tax %v, with it %v", inclusive, old, kept)
		}
		o, err := f.orders.Get(f.ctx, f.ws.ID, orders[1].ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := o.TaxByRate(); len(got) != 1 || got[0].Rate != 8.25 || got[0].TaxCents != domain.Cents(o.Tax) || o.HasTaxCategories() {
			t.Errorf("an old order by rate: %+v", got)
		}
	}
}

// The warning that an online price is below cost takes out the tax the
// product itself carries: 113 with 13% in it keeps 100, exempt keeps 113.
func TestBelowCostWarningUsesTheProductsTax(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, true, "", "")
	standard, exempt := f.product("STANDARD", 113, 105), f.product("EXEMPT", 113, 105)
	f.assign(exempt, f.category("Exempt", domain.TaxExempt, 0))
	for _, p := range []domain.Product{standard, exempt} {
		if err := SaveOnlinePublishing(f.ctx, f.pool, f.ws.ID, p.ID, OnlinePublishing{Published: true, PriceCents: 11300, Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := LoadStorefrontReadiness(f.ctx, f.pool, f.ws.ID)
	if err != nil || len(r.Warnings) != 1 || r.Warnings[0].ProductID != standard.ID {
		t.Errorf("warnings %+v (%v), want only the standard-rate product", r.Warnings, err)
	}
}

func TestTaxCategoryRules(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, false, "", "")
	finance := NewFinanceRepository(f.repos)
	p := f.product("BOOK", 100, 40)
	reduced := f.category("Reduced", domain.TaxTaxable, 5)

	// Another business can neither use nor change it, even by writing the row.
	other := newWorkspace(t, f.ctx, f.pool, "other@example.test")
	theirs, err := f.products.Create(f.ctx, domain.Product{WorkspaceID: other.ID, SKU: "X", Name: "X", Unit: "each", Price: 1, Status: "active"}, domain.User{ID: other.CreatedBy})
	if err != nil {
		t.Fatal(err)
	}
	theirs, _ = f.products.Get(f.ctx, other.ID, theirs.ID)
	theirs.TaxCategoryID = reduced.ID
	if _, err := f.products.Update(f.ctx, theirs, theirs.UpdatedAt, domain.User{ID: other.CreatedBy}, []string{"x"}); !errors.Is(err, ErrTaxCategory) {
		t.Errorf("another business's category on a product: %v", err)
	}
	if _, err := f.products.Create(f.ctx, domain.Product{WorkspaceID: other.ID, SKU: "Y", Name: "Y", Unit: "each", Status: "active", TaxCategoryID: reduced.ID}, domain.User{ID: other.CreatedBy}); !errors.Is(err, ErrTaxCategory) {
		t.Errorf("another business's category on a new product: %v", err)
	}
	var pg *pgconn.PgError
	if _, err := f.pool.Exec(f.ctx, `UPDATE products SET tax_category_id = $1 WHERE id = $2`, reduced.ID, theirs.ID); !errors.As(err, &pg) || pg.Code != "23503" {
		t.Errorf("the database accepted another business's category: %v", err)
	}
	changed := reduced
	changed.Rate = 1
	for who, err := range map[string]error{
		"another business's owner":            finance.SaveTaxCategory(f.ctx, other.ID, other.CreatedBy, reduced.String(), changed),
		"another business's owner, over here": finance.SaveTaxCategory(f.ctx, f.ws.ID, other.CreatedBy, reduced.String(), changed),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s changed the category: %v", who, err)
		}
	}
	if err := finance.SaveTaxCategory(f.ctx, f.ws.ID, f.actor.ID, "", domain.TaxCategory{Name: "reduced", Kind: domain.TaxExempt}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("two categories with one name: %v", err)
	}

	// A change needs the version that was shown, and saving twice is once.
	changed.Rate = 8
	if err := finance.SaveTaxCategory(f.ctx, f.ws.ID, f.actor.ID, "Reduced: 4%", changed); !errors.Is(err, ErrFinanceStale) {
		t.Errorf("a stale page saved: %v", err)
	}
	f.assign(p, reduced)
	sold := f.sale(domain.Discount{}, false, domain.OrderItem{ProductID: p.ID, Quantity: 2})
	if sold.Tax != 10 || sold.TaxRate != 5 {
		t.Fatalf("sale at the reduced rate: %+v", sold)
	}
	for range 2 {
		if err := finance.SaveTaxCategory(f.ctx, f.ws.ID, f.actor.ID, reduced.String(), changed); err != nil {
			t.Fatal(err)
		}
	}
	retired := f.findCategory("Reduced")
	if retired.Rate != 8 || retired.Products != 1 {
		t.Fatalf("after the change: %+v", retired)
	}
	was := retired.String()
	retired.Active = false
	var inUse *ErrTaxCategoryInUse
	if err := finance.SaveTaxCategory(f.ctx, f.ws.ID, f.actor.ID, was, retired); !errors.As(err, &inUse) || inUse.Products != 1 {
		t.Errorf("retiring a category in use: %v", err)
	}
	if next := f.sale(domain.Discount{}, false, domain.OrderItem{ProductID: p.ID, Quantity: 2}); next.Tax != 16 {
		t.Errorf("a new sale is taxed %v, want 16", next.Tax)
	}
	f.assign(p, domain.TaxCategory{})
	if err := finance.SaveTaxCategory(f.ctx, f.ws.ID, f.actor.ID, was, retired); err != nil {
		t.Fatal(err)
	}
	if got, err := f.products.Get(f.ctx, f.ws.ID, p.ID); err != nil || got.Tax != nil {
		t.Errorf("back at the standard rate: %+v %v", got.Tax, err)
	}
	now, _ := f.products.Get(f.ctx, f.ws.ID, p.ID)
	now.TaxCategoryID = retired.ID
	if _, err := f.products.Update(f.ctx, now, now.UpdatedAt, f.actor, []string{"x"}); !errors.Is(err, ErrTaxCategory) {
		t.Errorf("a retired category was given to a product: %v", err)
	}

	// The first sale still says 5%, and refunds 5%, after all of that.
	again, err := f.orders.Get(f.ctx, f.ws.ID, sold.ID)
	if err != nil || again.Tax != 10 || again.TaxByRate()[0].Rate != 5 || again.TaxByRate()[0].Category != "Reduced" {
		t.Errorf("the old sale now reads %+v (%v)", again.TaxByRate(), err)
	}
	if r := f.reverse(sold, domain.SaleRefund, map[int]domain.ReturnItem{sold.Items[0].ID: {Quantity: 1}}); r.NetCents != 10000 || r.TaxCents != 500 {
		t.Errorf("refund of the old sale: %+v", r)
	}

	history, err := finance.History(f.ctx, f.ws.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range history {
		if h.Field == domain.FieldTaxCategory {
			got = append(got, h.Old+" > "+h.New)
		}
	}
	if want := []string{"Reduced: 8% > Reduced: 8%, retired", "Reduced: 5% > Reduced: 8%", " > Reduced: 5%"}; !slices.Equal(got, want) {
		t.Errorf("history %q, want %q", got, want)
	}

	// An admin an owner hasn't allowed can't change categories.
	admin := newWorkspace(t, f.ctx, f.pool, "admin@example.test").CreatedBy
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, f.ws.ID, admin); err != nil {
		t.Fatal(err)
	}
	add := func() error {
		return finance.SaveTaxCategory(f.ctx, f.ws.ID, admin, "", domain.TaxCategory{Name: "Admin's", Kind: domain.TaxExempt})
	}
	if err := add(); !errors.Is(err, ErrNotFound) {
		t.Errorf("an admin who isn't allowed added a category: %v", err)
	}
	if err := finance.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, true); err != nil {
		t.Fatal(err)
	}
	if err := add(); err != nil {
		t.Errorf("an allowed admin: %v", err)
	}
}

type exportedFile struct {
	Header []string
	Rows   [][]string
}

type exportedFiles map[string]*exportedFile

type exportSink struct {
	files exportedFiles
	open  *exportedFile
}

func (s *exportSink) File(name string, header []string) error {
	s.open = &exportedFile{Header: slices.Clone(header)}
	s.files[name] = s.open
	return nil
}

func (s *exportSink) Row(cells []string) error {
	s.open.Rows = append(s.open.Rows, slices.Clone(cells))
	return nil
}

func TestTaxCategoryExportsAndDeletion(t *testing.T) {
	f := newTaxFixture(t)
	f.set(13, false, "", "")
	a, b := f.product("A", 10, 1), f.product("B", 20, 1)
	files := func() exportedFiles {
		t.Helper()
		out := exportedFiles{}
		if err := ExportWorkspace(f.ctx, f.repos, f.ws.ID, export.Access{Owner: true, Payroll: true}, &exportSink{files: out}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	o := f.sale(domain.Discount{}, false, domain.OrderItem{ProductID: a.ID, Quantity: 1}, domain.OrderItem{ProductID: b.ID, Quantity: 1})
	f.reverse(o, domain.SaleRefund, map[int]domain.ReturnItem{o.Items[1].ID: {Quantity: 1}})
	before := files()
	if _, ok := before["tax_categories"]; ok {
		t.Error("a business with no categories got a tax_categories file")
	}
	for name, last := range map[string]string{"products": "online_inquiry", "order_items": "pack_id", "sale_reversal_items": "cost_cents"} {
		if h := before[name].Header; h[len(h)-1] != last {
			t.Errorf("%s ends in %q for a business with no categories, want %q", name, h[len(h)-1], last)
		}
	}

	f.assign(b, f.category("Reduced", domain.TaxTaxable, 5))
	o = f.sale(domain.Discount{}, false, domain.OrderItem{ProductID: a.ID, Quantity: 1}, domain.OrderItem{ProductID: b.ID, Quantity: 1})
	f.reverse(o, domain.SaleRefund, map[int]domain.ReturnItem{o.Items[1].ID: {Quantity: 1}})
	after := files()
	last := func(name string, n int) string {
		x := after[name]
		row := x.Rows[len(x.Rows)-1]
		return strings.Join(x.Header[len(x.Header)-n:], ",") + " " + strings.Join(row[len(row)-n:], ",")
	}
	for got, want := range map[string]string{
		last("products", 1):            "tax_category_id " + strconv.Itoa(f.findCategory("Reduced").ID),
		last("order_items", 5):         "tax_category,tax_kind,tax_rate,net_cents,tax_cents Reduced,taxable,5.000,2000,100",
		last("sale_reversal_items", 2): "net_cents,tax_cents 2000,100",
	} {
		if got != want {
			t.Errorf("export says %q, want %q", got, want)
		}
	}
	if x := after["tax_categories"]; x == nil || len(x.Rows) != 1 || x.Rows[0][1] != "Reduced" {
		t.Errorf("tax_categories: %+v", x)
	}

	sales, err := AccountantSales(f.ctx, f.pool, f.ws.ID, f.day, f.day, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sales {
		var net, tax int64
		for _, x := range s.ByRate {
			net, tax = net+x.Net, tax+x.TaxCents
		}
		if net != s.NetCents || tax != s.TaxCents || len(s.ByRate) == 0 {
			t.Errorf("%s of order %d: rates add to %d + %d, row is %d + %d", s.Kind, s.OrderNumber, net, tax, s.NetCents, s.TaxCents)
		}
	}

	// The down migration refuses while a category exists.
	down, err := filepath.Glob("../../db/migrations/*_tax_categories.down.sql")
	if err != nil || len(down) != 1 {
		t.Fatal(down, err)
	}
	sql, err := os.ReadFile(down[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, "BEGIN; "+string(sql)+" ROLLBACK;"); err == nil || !strings.Contains(err.Error(), "tax categories") {
		t.Errorf("the down migration ran with a category in use: %v", err)
	}

	if err := DeleteWorkspace(f.ctx, f.repos, f.ws.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM tax_categories`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d categories left after deleting the business (%v)", left, err)
	}
	// With none, it runs and can be applied again.
	if _, err := f.pool.Exec(f.ctx, "BEGIN; "+string(sql)+" ROLLBACK;"); err != nil {
		t.Errorf("down migration without categories: %v", err)
	}
}
