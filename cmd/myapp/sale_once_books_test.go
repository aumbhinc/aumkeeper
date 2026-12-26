package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// bookSale is one sale as a cashier rings it up. Sales tax is a property of
// the sale, not of a product: exempt sales are the untaxed ones.
type bookSale struct {
	name      string
	lines     []bookLine
	orderDisc string
	exempt    bool
	pay       string // "cash", "card" or "split"
	tendered  int64  // cash handed over beyond the total, in cents
}

type bookLine struct {
	sku  string
	qty  int
	disc string
}

// The products have prices and costs that don't come out even.
var bookProducts = []struct {
	sku         string
	price, cost float64
}{{"TEA", 4.35, 1.83}, {"RICE", 12.99, 8.11}, {"SOAP", 0.99, 0.37}}

const bookTaxRate = 8.25

var bookSales = []bookSale{
	{name: "taxed, cash with change", lines: []bookLine{{"TEA", 3, ""}}, pay: "cash", tendered: 565},
	{name: "taxed, card", lines: []bookLine{{"RICE", 2, ""}, {"SOAP", 5, ""}}, pay: "card"},
	{name: "untaxed, cash", lines: []bookLine{{"RICE", 1, ""}, {"TEA", 1, ""}}, exempt: true, pay: "cash"},
	{name: "taxed, line discount, split", lines: []bookLine{{"RICE", 3, "10%"}, {"TEA", 2, ""}}, pay: "split"},
	{name: "untaxed, line and sale discount, card", lines: []bookLine{{"TEA", 7, "1.11"}, {"SOAP", 1, ""}}, orderDisc: "5%", exempt: true, pay: "card"},
	{name: "taxed, line discount, cash", lines: []bookLine{{"SOAP", 9, "0.50"}}, pay: "cash"},
	{name: "untaxed, split", lines: []bookLine{{"SOAP", 2, ""}, {"RICE", 1, "33%"}}, exempt: true, pay: "split"},
	{name: "taxed, sale discount, split", lines: []bookLine{{"TEA", 1, ""}, {"RICE", 1, ""}, {"SOAP", 1, ""}}, orderDisc: "2.00", pay: "split"},
}

// price works out a sale's net and tax in cents, as the till shows them.
func (s bookSale) price(t *testing.T) (net, tax int64) {
	t.Helper()
	parse := func(d string) domain.Discount {
		v, err := domain.ParseDiscount(d)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	var lines []domain.PriceLine
	for _, l := range s.lines {
		for _, p := range bookProducts {
			if p.sku == l.sku {
				lines = append(lines, domain.PriceLine{UnitCents: domain.Cents(p.price), Quantity: l.qty, Discount: parse(l.disc)})
			}
		}
	}
	rate := bookTaxRate
	if s.exempt {
		rate = 0
	}
	_, totals, err := domain.PriceSale(lines, parse(s.orderDisc), domain.SaleTax{Rate: rate})
	if err != nil {
		t.Fatal(err)
	}
	return totals.Total - totals.Tax, totals.Tax
}

func (s bookSale) cost() (cents int64) {
	for _, l := range s.lines {
		for _, p := range bookProducts {
			if p.sku == l.sku {
				cents += domain.Cents(p.cost) * int64(l.qty)
			}
		}
	}
	return cents
}

// bookShop is a business that sells bookProducts.
type bookShop struct {
	shopClient
	pool *pgxpool.Pool
	ws   int
	ids  map[string]int // by SKU
}

func newBookShop(t *testing.T, ctx context.Context, pool *pgxpool.Pool, app http.Handler, name string) bookShop {
	t.Helper()
	acct := newAccount(t, ctx, pool, name+"@books.example")
	repos := repository.New(pool)
	s := bookShop{shopClient: shopClient{t: t, app: app, token: strings.Repeat(name[:1], 43)}, pool: pool, ws: acct.Workspace.ID, ids: map[string]int{}}
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, acct.User.ID, scheduleTokenHash(s.token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := repository.NewOrderRepository(repos).SetTaxRate(ctx, s.ws, acct.User.ID, bookTaxRate); err != nil {
		t.Fatal(err)
	}
	for _, p := range bookProducts {
		made, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: s.ws, SKU: p.sku, Name: p.sku, Unit: "each",
			Price: p.price, Cost: p.cost, StockQuantity: 1000, Status: domain.ProductStatusActive}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		s.ids[p.sku] = made.ID
	}
	return s
}

func (b bookShop) charge(s bookSale, key string) int {
	net, tax := s.price(b.t)
	total := net + tax
	form := url.Values{"token": {key}, "customer": {"walkin"}, "action": {"charge"}, "orderDiscount": {s.orderDisc}}
	if s.exempt {
		form.Set("taxExempt", "1")
	}
	for _, l := range s.lines {
		form.Add("product", strconv.Itoa(b.ids[l.sku]))
		form.Add("quantity", strconv.Itoa(l.qty))
		form.Add("discount", l.disc)
	}
	pay := func(method string, cents int64) {
		form.Add("payMethod", method)
		form.Add("payAmount", domain.DecimalString(cents))
	}
	switch s.pay {
	case "split":
		pay(domain.PayCash, total/3)
		pay(domain.PayCard, total-total/3)
	default:
		pay(s.pay, total)
	}
	if s.tendered > 0 {
		form.Set("tendered", domain.DecimalString(total+s.tendered))
	}
	return b.do(http.MethodPost, "/addorder", form).Code
}

// json sends a parked sale request.
func (b bookShop) json(path string, body any) string {
	raw, err := json.Marshal(body)
	if err != nil {
		b.t.Error(err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, bytes.NewReader(raw))
	req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: b.token})
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://app.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	b.app.ServeHTTP(rec, req)
	return rec.Body.String()
}

func (b bookShop) park(s bookSale, key string) string {
	var lines []map[string]any
	for _, l := range s.lines {
		lines = append(lines, map[string]any{"id": b.ids[l.sku], "qty": l.qty, "disc": l.disc})
	}
	return b.json("/addorder/parked", map[string]any{"label": s.name, "cart": map[string]any{
		"walk_in": true, "level": "retail", "order_disc": s.orderDisc, "exempt": s.exempt, "lines": lines, "token": key}})
}

// startOver reports whether the server said the sale was never recorded.
func (b bookShop) startOver(key string) bool {
	return strings.Contains(b.do(http.MethodPost, "/addorder/startover", url.Values{"token": {key}}).Body.String(), `"id":0`)
}

// books adds up everything the sales touched, in cents and units.
func (b bookShop) books(ctx context.Context) map[string]int64 {
	b.t.Helper()
	out := map[string]int64{}
	sums := func(prefix, sql string) {
		b.t.Helper()
		rows, err := b.pool.Query(ctx, sql, b.ws)
		if err != nil {
			b.t.Fatalf("%s: %v", prefix, err)
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var v int64
			if err := rows.Scan(&k, &v); err != nil {
				b.t.Fatalf("%s: %v", prefix, err)
			}
			out[prefix+" "+k] = v
		}
		if err := rows.Err(); err != nil {
			b.t.Fatalf("%s: %v", prefix, err)
		}
	}
	sums("account", `SELECT a.code || ' ' || a.name, SUM(CASE WHEN a.normal_side = 'debit' THEN l.debit_cents - l.credit_cents ELSE l.credit_cents - l.debit_cents END)::bigint
		FROM accounting_lines l JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id AND j.posted
		WHERE l.workspace_id = $1 GROUP BY 1`)
	sums("journals out of balance by", `SELECT 'cents', COALESCE(SUM(abs(d)), 0)::bigint FROM
		(SELECT SUM(debit_cents - credit_cents) d FROM accounting_lines WHERE workspace_id = $1 GROUP BY journal_id) x`)
	sums("journals not posted", `SELECT 'count', count(*) FROM accounting_journals WHERE workspace_id = $1 AND NOT posted`)
	sums("payments", `SELECT method, SUM((amount * 100)::bigint)::bigint FROM invoice_payments WHERE workspace_id = $1 GROUP BY 1`)
	sums("orders", `SELECT 'total', SUM((total * 100)::bigint)::bigint FROM orders WHERE workspace_id = $1 AND status = 'fulfilled'
		UNION ALL SELECT 'tax', SUM((tax * 100)::bigint)::bigint FROM orders WHERE workspace_id = $1 AND status = 'fulfilled'
		UNION ALL SELECT 'not fulfilled', COALESCE(SUM((total * 100)::bigint), 0)::bigint FROM orders WHERE workspace_id = $1 AND status <> 'fulfilled'`)
	sums("invoices", `SELECT 'amount', SUM((amount * 100)::bigint)::bigint FROM invoices WHERE workspace_id = $1
		UNION ALL SELECT 'paid', SUM((amount_paid * 100)::bigint)::bigint FROM invoices WHERE workspace_id = $1`)
	sums("stock on hand", `SELECT sku, stock_quantity::bigint FROM products WHERE workspace_id = $1`)
	sums("stock sold", `SELECT p.sku, SUM(m.change)::bigint FROM stock_movements m JOIN products p ON p.id = m.product_id WHERE m.workspace_id = $1 AND m.change < 0 GROUP BY 1`)
	sums("stock value", `SELECT 'cost', SUM(stock_quantity * (cost * 100)::bigint)::bigint FROM products WHERE workspace_id = $1`)
	sums("parked", `SELECT 'open', count(*) FROM parked_sales WHERE workspace_id = $1 AND status = 'parked'`)

	repos := repository.New(b.pool)
	var day time.Time
	if err := b.pool.QueryRow(ctx, `SELECT max(order_date) FROM orders WHERE workspace_id = $1`, b.ws).Scan(&day); err != nil {
		b.t.Fatal(err)
	}
	drawer, err := repository.NewCashDrawerStore(repos).Read(ctx, b.ws, day)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, tender := range drawer.Tenders {
		out["drawer expects "+tender.Method] = tender.Expected
	}
	report, err := repository.NewReportRepository(repos).Executive(ctx, b.ws, day, day, day, day, day.AddDate(0, 0, 1))
	if err != nil {
		b.t.Fatal(err)
	}
	if !report.GrossProfitKnown {
		b.t.Error("the report can't give gross profit")
	}
	for k, v := range map[string]float64{"sales": report.Sales, "sales tax": report.SalesTax, "gross profit": report.GrossProfit, "collected": report.Collected, "invoiced": report.Invoiced, "outstanding": report.Outstanding} {
		out["report "+k] = domain.Cents(v)
	}
	// The sales and tax report an accountant downloads: its totals.
	d := day.Format(time.DateOnly)
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(b.page("/executive/export.csv?kind=sales&from="+d+"&to="+d), "\ufeff"))).ReadAll()
	if err != nil {
		b.t.Fatal(err)
	}
	cols := map[string]int{}
	for _, r := range rows {
		if len(r) > 1 && r[1] == "Type" {
			for i, name := range r {
				cols[name] = i
			}
		}
		if len(r) != len(cols) || (r[1] != "Total" && r[1] != "Tax at rate") {
			continue
		}
		for name, col := range map[string]string{"Net sales": "net", "Tax": "tax", "Total": "total"} {
			v, err := strconv.ParseFloat(r[cols[name]], 64)
			if err != nil {
				b.t.Fatalf("sales and tax report %q: %v", r, err)
			}
			key := "tax report " + r[1] + " " + col
			if r[1] != "Total" {
				key += " " + r[cols["Tax rate (%)"]]
			}
			out[key] = domain.Cents(v)
		}
	}
	return out
}

// However often and in whatever order a sale is charged, parked and started
// over with its one-time key, the books, the drawer, the stock and the
// reports end up as if it had been rung up once (#1413). Everything is
// compared by its sum, with a control business that makes each sale once.
func TestSaleOnceInTheBooks(t *testing.T) {
	ctx := context.Background()
	pool := isolatedPool(t, ctx, largeCatalogDB(t), "sale_once_books")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	control, busy := newBookShop(t, ctx, pool, app, "control"), newBookShop(t, ctx, pool, app, "busy")

	// Each sale four times: once with each request let in first, and once
	// with all of them let go together.
	const charge, park, startOver, race = 0, 1, 2, 3
	var net, tax, cost, cash, card int64
	outcomes := map[string]int{}
	for i, s := range bookSales {
		for first := range 4 {
			n, x := s.price(t)
			net, tax, cost = net+n, tax+x, cost+s.cost()
			switch s.pay {
			case "cash":
				cash += n + x
			case "card":
				card += n + x
			default:
				cash, card = cash+(n+x)/3, card+(n+x)-(n+x)/3
			}
			if code := control.charge(s, fmt.Sprintf("once-%d-%d", i, first)); code != http.StatusSeeOther {
				t.Fatalf("control %s: status %d", s.name, code)
			}

			key := fmt.Sprintf("many-%d-%d", i, first)
			var mu sync.Mutex
			freed := false // some start over said the sale was never recorded
			do := map[int]func(){
				charge: func() { busy.charge(s, key) },
				park:   func() { busy.park(s, key) },
				startOver: func() {
					if busy.startOver(key) {
						mu.Lock()
						freed = true
						mu.Unlock()
					}
				},
			}
			if first != race {
				do[first]()
			}
			var wg sync.WaitGroup
			for range 3 {
				for _, what := range []int{startOver, charge, park} {
					wg.Add(1)
					go func() { defer wg.Done(); do[what]() }()
				}
			}
			wg.Wait()

			// Then what the staff do next, going by what they were told: a
			// parked sale is resumed and charged; one that was started over
			// is rung up again. Each of those is sent several times too.
			again := func(key string) {
				var wg sync.WaitGroup
				for range 3 {
					wg.Add(1)
					go func() { defer wg.Done(); busy.charge(s, key) }()
				}
				wg.Wait()
			}
			var id int
			if err := pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM parked_sales WHERE workspace_id = $1 AND status = 'parked'`, busy.ws).Scan(&id); err != nil {
				t.Fatal(err)
			}
			switch {
			case id != 0:
				outcomes["parked"]++
				for range 2 {
					if body := busy.json(fmt.Sprintf("/addorder/parked/%d/open", id), map[string]any{"token": key + "-r"}); !strings.Contains(body, `"resumed"`) {
						t.Fatalf("%s: resume: %s", s.name, body)
					}
				}
				again(key + "-r")
			case freed:
				outcomes["started over"]++
				again(key + "-n")
			default:
				outcomes["charged"]++
			}
		}
	}
	t.Logf("who came first: %v", outcomes)
	for _, what := range []string{"charged", "parked", "started over"} {
		if outcomes[what] == 0 {
			t.Errorf("no sale was %s first, so that path was not tried", what)
		}
	}

	want, got := control.books(ctx), busy.books(ctx)
	// The control itself is right: its sums are the sales' own.
	for k, v := range map[string]int64{
		"report sales": net, "report sales tax": tax, "report gross profit": net - cost, "report collected": net + tax,
		"tax report Total net": net, "tax report Total tax": tax, "tax report Total total": net + tax,
		"orders total": net + tax, "orders tax": tax, "orders not fulfilled": 0, "invoices amount": net + tax, "invoices paid": net + tax,
		"payments cash": cash, "payments card": card, "drawer expects cash": cash, "drawer expects card": card,
		"account 2130 Sales tax payable": tax, "journals out of balance by cents": 0, "journals not posted count": 0, "parked open": 0,
	} {
		if w, ok := want[k]; !ok || w != v {
			t.Errorf("control: %s = %d (there: %v), want %d", k, w, ok, v)
		}
	}
	codes := map[string]int64{"4": net, "5": cost, "1160": -cost, "1100": cash}
	for prefix, v := range codes {
		sum, found := int64(0), false
		for k, w := range want {
			if strings.HasPrefix(k, "account "+prefix) {
				sum, found = sum+w, true
			}
		}
		if !found || sum != v {
			t.Errorf("control: accounts %s… = %d (found: %v), want %d", prefix, sum, found, v)
		}
	}
	if !maps.Equal(want, got) {
		for k, w := range want {
			if g, ok := got[k]; !ok || g != w {
				t.Errorf("%s = %d (there: %v), want %d as in the control", k, g, ok, w)
			}
		}
		for k, g := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("%s = %d, which the control doesn't have", k, g)
			}
		}
	}
	if len(want) < 30 {
		t.Errorf("only %d sums compared: %v", len(want), want)
	}
	t.Logf("%d sums equal; revenue %d, tax %d, cost of goods %d, cash %d, card %d cents", len(want), net, tax, cost, cash, card)
}
