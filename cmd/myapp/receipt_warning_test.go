package main

import (
	"context"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Prices that split and tax (10%) to whole cents: a $20, b $12.50, c $10.
var warnPrices = map[string]float64{"a": 20, "b": 12.50, "c": 10}

// warnShop is a business that takes sales with products a, b and c.
type warnShop struct {
	t             *testing.T
	pool          *pgxpool.Pool
	ws            int
	owner, member shopClient
	ids           map[string]int
	n             *int
}

func newWarnShop(t *testing.T, ctx context.Context, pool *pgxpool.Pool, app http.Handler, name string) warnShop {
	t.Helper()
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	acct := newAccount(t, ctx, pool, name+"@warn.example")
	clerk, err := accounts.UpsertUser(ctx, name+"-clerk@warn.example")
	if err != nil {
		t.Fatal(err)
	}
	s := warnShop{t: t, pool: pool, ws: acct.Workspace.ID, ids: map[string]int{}, n: new(int)}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, s.ws, clerk.ID); err != nil {
		t.Fatal(err)
	}
	for i, user := range []int{acct.User.ID, clerk.ID} {
		token := strings.Repeat(string(name[0])+strconv.Itoa(i), 22)[:43]
		if err := accounts.CreateSession(ctx, user, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		c := shopClient{t: t, app: app, token: token}
		if i == 0 {
			s.owner = c
		} else {
			s.member = c
		}
	}
	if err := repository.NewOrderRepository(repos).SetTaxRate(ctx, s.ws, acct.User.ID, 10); err != nil {
		t.Fatal(err)
	}
	for sku, price := range warnPrices {
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: s.ws, SKU: sku, Name: sku, Unit: "each",
			Price: price, Cost: price - 4.11, StockQuantity: 100000, Status: domain.ProductStatusActive}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		s.ids[sku] = p.ID
	}
	return s
}

func (s warnShop) key() string { *s.n++; return fmt.Sprintf("receipt-warning-%06d", *s.n) }

// basket is what is sold ("ab"), the sale discount and how it is paid: cents
// by method, or all of it by one method when method is set.
type basket struct {
	items, disc, method string
	split               map[string]int64
}

func (b basket) total() int64 {
	var cents int64
	for _, sku := range b.items {
		cents += domain.Cents(warnPrices[string(sku)])
	}
	if b.disc != "" {
		d, _ := strconv.ParseFloat(b.disc, 64)
		cents -= domain.Cents(d)
	}
	return cents * 11 / 10
}

func (s warnShop) post(c shopClient, path string, form url.Values, want string) string {
	s.t.Helper()
	rec := c.do(http.MethodPost, path, form)
	to := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(to, want) {
		s.t.Errorf("POST %s: status %d to %q, want %q", path, rec.Code, to, want)
	}
	return to
}

func (s warnShop) sell(c shopClient, key, action string, b basket) string {
	s.t.Helper()
	form := url.Values{"customer": {"walkin"}, "token": {key}, "action": {action}, "orderDiscount": {b.disc}}
	for _, sku := range b.items {
		form.Add("product", strconv.Itoa(s.ids[string(sku)]))
		form.Add("quantity", "1")
	}
	split := b.split
	if split == nil && b.method != "" {
		split = map[string]int64{b.method: b.total()}
	}
	for method, cents := range split {
		form.Add("payMethod", method)
		form.Add("payAmount", domain.DecimalString(cents))
	}
	return s.post(c, "/addorder", form, "/")
}

func (s warnShop) id(sql string, arg any) string {
	s.t.Helper()
	var id int
	if err := s.pool.QueryRow(context.Background(), sql, s.ws, arg).Scan(&id); err != nil {
		s.t.Fatalf("%s: %v", sql, err)
	}
	return strconv.Itoa(id)
}

func (s warnShop) order(key string) string {
	s.t.Helper()
	return s.id(`SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, key)
}

func (s warnShop) invoice(order string) string {
	s.t.Helper()
	return s.id(`SELECT id FROM invoices WHERE workspace_id = $1 AND order_id = $2::text::bigint`, order)
}

func (s warnShop) status(c shopClient, order, status string) {
	s.t.Helper()
	s.post(c, "/orders/"+order+"/status", url.Values{"status": {status}}, "done="+status)
}

func (s warnShop) bill(c shopClient, order string) string {
	s.t.Helper()
	s.post(c, "/invoices", url.Values{"order": {order}}, "done=created")
	return s.invoice(order)
}

func (s warnShop) pay(c shopClient, invoice, method string, cents int64) {
	s.t.Helper()
	s.post(c, "/invoices/"+invoice+"/payments", url.Values{"amount": {domain.DecimalString(cents)}, "method": {method}, "requestKey": {s.key()}}, "done=payment")
}

// giveBack fills in Refund or void on a receipt page: a void, or a refund of
// the items named, putting them back in stock only when tick is set.
func (s warnShop) giveBack(c shopClient, at, order, kind, items string, tick bool) (after string) {
	s.t.Helper()
	page := c.page(at)
	token := regexp.MustCompile(`name="token" value="([^"]+)"`).FindStringSubmatch(page)
	if token == nil || !strings.Contains(page, "<summary>Refund or void</summary>") || !strings.Contains(page, `value="`+kind+`"`) {
		s.t.Errorf("%s doesn't offer a %s", at, kind)
		return ""
	}
	form := url.Values{"token": {token[1]}, "kind": {kind}, "reason": {"Test"}}
	if kind == "refund" {
		found := 0
		for _, m := range regexp.MustCompile(`(?s)<legend>(.)</legend>.*?name="quantity-(\d+)"`).FindAllStringSubmatch(page, -1) {
			if strings.Contains(items, m[1]) {
				found++
				form.Set("quantity-"+m[2], "1")
				if tick {
					form.Set("restock-"+m[2], "1")
				}
			}
		}
		if found != len(items) {
			s.t.Errorf("%s offers %d of the items %q to refund", at, found, items)
		}
	}
	path := regexp.MustCompile(`(?s)<form method="post" action="([^"]+)"`).FindStringSubmatch(page[strings.Index(page, "<summary>Refund or void"):])[1]
	review := c.do(http.MethodPost, html.UnescapeString(path), form).Body.String()
	confirm := regexp.MustCompile(`name="confirmation" value="([a-f0-9]{64})"`).FindStringSubmatch(review)
	if confirm == nil {
		s.t.Errorf("the %s can't be reviewed", kind)
		return ""
	}
	if !strings.Contains(review, "No payment needs to be returned") {
		box := review[max(0, strings.Index(review, `type="checkbox" required`)-400):]
		if !strings.Contains(box, "give money back only if you really took it that way") || !strings.Contains(box, "or never took it that way") {
			s.t.Errorf("the review of a %s asks for money that may never have been taken", kind)
		}
	}
	if strings.Contains(page, `id="not-recorded"`) != strings.Contains(review, `id="not-recorded"`) {
		s.t.Errorf("the warning doesn't stay through the review of a %s", kind)
	}
	form.Set("confirmation", confirm[1])
	after = s.post(c, html.UnescapeString(path), form, "reversed=1")
	if kind == "void" && strings.Contains(page, `id="not-recorded"`) {
		if _, text, _ := readWarning(c.page(after)); len(text) == 0 || !strings.Contains(text[0], "ring it up as a new sale") {
			s.t.Errorf("after the void, the page says %q, not to ring it up", text)
		}
	}
	return after
}

// sums are what the sales so far did: net revenue, tax, cost of goods and what
// is owed, from the books; net sales and tax as reported; money by tender; and
// stock, inventory and sales left unfulfilled.
func (s warnShop) sums() map[string]int64 {
	s.t.Helper()
	out := map[string]int64{}
	for _, sql := range []string{
		`SELECT CASE WHEN a.code LIKE '4%' THEN 'revenue' WHEN a.code LIKE '5%' THEN 'cost of goods' WHEN a.code = '2130' THEN 'tax payable'
			WHEN a.code = '1160' THEN 'inventory' WHEN a.code = '1150' THEN 'owed by customers' ELSE 'other, net' END,
			SUM(l.debit_cents - l.credit_cents)::bigint
			FROM accounting_lines l JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
			JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id AND j.posted
			WHERE l.workspace_id = $1 GROUP BY 1`,
		`SELECT 'reported sales', COALESCE(SUM(net_cents), 0)::bigint FROM financial_sales_events WHERE workspace_id = $1`,
		`SELECT 'reported tax', COALESCE(SUM(tax_cents), 0)::bigint FROM financial_sales_events WHERE workspace_id = $1`,
		`SELECT 'money by ' || method, SUM(cents)::bigint FROM financial_tender_events WHERE workspace_id = $1 GROUP BY 1`,
		`SELECT 'stock of ' || sku, stock_quantity::bigint FROM products WHERE workspace_id = $1`,
		`SELECT 'still open', count(*) FROM orders WHERE workspace_id = $1 AND status = 'open'`,
	} {
		rows, err := s.pool.Query(context.Background(), sql, s.ws)
		if err != nil {
			s.t.Fatal(err)
		}
		for rows.Next() {
			var k string
			var v int64
			if err := rows.Scan(&k, &v); err != nil {
				s.t.Fatal(err)
			}
			out[k] = v
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			s.t.Fatal(err)
		}
	}
	return out
}

// tills is the money recorded by hand or sale: the last payment and refund,
// and what is held of each tender.
func (s warnShop) tills() (payment, refund int64, held map[string]int64) {
	s.t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT (SELECT COALESCE(max(id), 0) FROM invoice_payments), (SELECT COALESCE(max(id), 0) FROM sale_reversals)`).Scan(&payment, &refund); err != nil {
		s.t.Fatal(err)
	}
	return payment, refund, s.money(`SELECT method, SUM(cents)::bigint FROM financial_tender_events WHERE workspace_id = $1 AND $2::bigint IS NOT NULL GROUP BY 1`, 0)
}

func (s warnShop) money(sql string, after int64) map[string]int64 {
	s.t.Helper()
	rows, err := s.pool.Query(context.Background(), sql, s.ws, after)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var method string
		var cents int64
		if err := rows.Scan(&method, &cents); err != nil {
			s.t.Fatal(err)
		}
		out[method] = cents
	}
	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// falseMoney finds payments recorded since the tills were read that the
// customer didn't make, and refunds of anything but what this sale had
// recorded by then (recorded, by tender). Netting to nothing doesn't excuse
// them.
func (s warnShop) falseMoney(payment, refund int64, recorded map[string]int64, truth basket) (wrong []string) {
	s.t.Helper()
	made := truth.split
	if made == nil {
		made = map[string]int64{truth.method: truth.total()}
	}
	for method, cents := range s.money(`SELECT method, SUM((amount * 100)::bigint)::bigint FROM invoice_payments WHERE workspace_id = $1 AND id > $2 GROUP BY 1`, payment) {
		if cents > made[method] {
			wrong = append(wrong, fmt.Sprintf("false payment: %d by %s recorded, %d made", cents, method, made[method]))
		}
	}
	for method, cents := range s.money(`SELECT t.method, SUM(t.amount_cents)::bigint FROM sale_reversal_tenders t JOIN sale_reversals r ON r.id = t.reversal_id
		JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1 AND r.id > $2 GROUP BY 1`, refund) {
		if cents > recorded[method] {
			wrong = append(wrong, fmt.Sprintf("false refund: %d by %s, of %d recorded", cents, method, recorded[method]))
		}
	}
	return wrong
}

func since(before, after map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for k, v := range after {
		if v != before[k] {
			out[k] = v - before[k]
		}
	}
	return out
}

func without(items, less string) string {
	for _, sku := range less {
		items = strings.Replace(items, string(sku), "", 1)
	}
	return items
}

// The things a warning can say to do, in the order they are met in a sentence.
var warnActions = regexp.MustCompile(`mark the order fulfilled|cancel the order|void its invoice|remove the payments on its invoice|create its invoice|` +
	`record the balance on it(?:s invoice)?|correct the payment on its invoice|void it (?:below|on its receipt)|` +
	`refund (?:all of it|the rest|what they are not taking) (?:below|on its receipt)(?: with “Put returned items back in stock” ticked)?|` +
	`ring up what is missing from ORD-\d+ as a new sale|ring up what the customer is taking as it was really paid|ring it up (?:again as it was really paid|as a new sale)`)

// What it says besides: facts, and things to look at.
var warnFacts = regexp.MustCompile(`^(Recorded as .*|\$[\d.]+ of \$[\d.]+ is recorded as paid\.|Don’t ring it up again\.|Check the amount you took against .*|If the customer paid twice, give the second payment back\.|This only corrects the record\. Give money back only if you really took it that way\.)$`)

// follow does what the sentences say, to the letter, as viewer c who reads
// them on the receipt at. recorded is what the order still holds, taking what
// the customer leaves with and how they pay. It returns what was done.
func (s warnShop) follow(c shopClient, order, at, href string, text []string, recorded string, taking basket) (done []string) {
	s.t.Helper()
	for _, line := range text {
		acts := warnActions.FindAllString(strings.ToLower(line[:1])+line[1:], -1)
		if len(acts) == 0 {
			if !warnFacts.MatchString(line) {
				s.t.Errorf("not a sentence this test knows: %q", line)
			}
			continue
		}
		who := c
		if strings.Contains(line, "sk an owner or admin") {
			if c.token != s.member.token {
				s.t.Errorf("an owner is told %q", line)
			}
			who = s.owner
		}
		started := false // whether the page the button opens was used
		offered := func(page, what string) {
			s.t.Helper()
			if body := who.page(page); !strings.Contains(body, what) {
				s.t.Errorf("%s doesn't offer %s", page, what)
			}
			if who.token == c.token && !started && href != page {
				s.t.Errorf("%q starts on %s, but the button opens %q", line, page, href)
			}
			started = true
		}
		orderPage := "/orders?id=" + order
		receipt := "/orders/" + order + "/receipt"
		for _, act := range acts {
			done = append(done, regexp.MustCompile(`ORD-\d+`).ReplaceAllString(act, "ORD-x"))
			where := receipt
			if strings.Contains(act, " below") {
				where = at
			}
			switch {
			case act == "mark the order fulfilled":
				offered(orderPage, `value="fulfilled"`)
				s.status(who, order, "fulfilled")
			case act == "cancel the order":
				offered(orderPage, `value="cancelled"`)
				s.status(who, order, "cancelled")
				recorded = ""
			case act == "create its invoice":
				offered(orderPage, "Create invoice")
				s.bill(who, order)
			case strings.HasSuffix(act, "on its invoice"), act == "void its invoice", act == "record the balance on it":
				inv := s.invoice(order)
				page := "/invoices?id=" + inv
				switch act {
				case "void its invoice":
					offered(page, "Void invoice")
					s.post(who, "/invoices/"+inv+"/status", url.Values{"status": {"void"}}, "done=void")
				case "record the balance on its invoice", "record the balance on it":
					offered(page, `action="/invoices/`+inv+`/payments"`)
					var due int64
					if err := s.pool.QueryRow(context.Background(), `SELECT ((amount - amount_paid) * 100)::bigint FROM invoices WHERE id = $1`, inv).Scan(&due); err != nil {
						s.t.Fatal(err)
					}
					s.pay(who, inv, taking.method, due)
				default: // remove or correct
					offered(page, "/delete")
					for _, m := range regexp.MustCompile(`action="(/invoices/`+inv+`/payments/\d+/delete)"`).FindAllStringSubmatch(who.page(page), -1) {
						s.post(who, m[1], nil, "done=payment_removed")
					}
					if act == "correct the payment on its invoice" {
						s.pay(who, inv, taking.method, taking.total())
					}
				}
			case strings.HasPrefix(act, "void it "):
				s.giveBack(who, where, order, "void", "", false)
				recorded = ""
			case strings.HasPrefix(act, "refund "):
				back := recorded
				if strings.Contains(act, "not taking") {
					back = without(recorded, taking.items)
				}
				s.giveBack(who, where, order, "refund", back, strings.HasSuffix(act, "ticked"))
				recorded = without(recorded, back)
			case strings.HasPrefix(act, "ring up what is missing"):
				s.sell(c, s.key(), "charge", basket{items: without(taking.items, recorded), method: taking.method})
			case strings.HasPrefix(act, "ring"):
				s.sell(c, s.key(), "charge", taking)
			}
		}
	}
	return done
}

var warnBox = regexp.MustCompile(`(?s)id="not-recorded"[^>]*>(.*?)</div>`)

// readWarning is the warning on a receipt page: its title, sentences and link.
func readWarning(page string) (title string, text []string, href string) {
	m := warnBox.FindStringSubmatch(page)
	if m == nil {
		return "", nil, ""
	}
	title = html.UnescapeString(regexp.MustCompile(`<strong>(.*?)</strong>`).FindStringSubmatch(m[1])[1])
	for _, p := range regexp.MustCompile(`<p>(.*?)</p>`).FindAllStringSubmatch(m[1], -1) {
		text = append(text, html.UnescapeString(p[1]))
	}
	if h := regexp.MustCompile(`href="([^"]*)"`).FindStringSubmatch(m[1]); h != nil {
		href = html.UnescapeString(h[1])
	}
	return title, text, href
}

// A sale is recorded and something becomes of it; then another tab sends it
// again, different, with the same key. Whoever follows the receipt's warning
// to the letter ends up with the books, taxes, stock, cost of goods and money
// by tender of one sale of what the customer takes and pays, as a control
// business makes it (#1413). Every state, difference and kind of viewer.
// RECEIPT_WARNINGS=file writes the wording out as a table.
func TestReceiptWarningActions(t *testing.T) {
	ctx := context.Background()
	pool := isolatedPool(t, ctx, largeCatalogDB(t), "receipt_actions")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	shop, control := newWarnShop(t, ctx, pool, app, "shop"), newWarnShop(t, ctx, pool, app, "control")

	first := basket{items: "ab", method: "card"} // $35.75 with tax
	save := func(s warnShop, k string) string { s.sell(s.owner, k, "save", basket{items: "ab"}); return s.order(k) }
	charge := func(s warnShop, k string) string { s.sell(s.owner, k, "charge", first); return s.order(k) }
	billed := func(s warnShop, k string) (o, inv string) { o = save(s, k); return o, s.bill(s.owner, o) }
	receipt := func(o string) string { return "/orders/" + o + "/receipt" }
	states := []struct {
		name string
		make func(s warnShop, k string)
		left string // what the order holds by then
		paid int64  // cents already paid by card on an order still owing
	}{
		{"cancelled", func(s warnShop, k string) { s.status(s.owner, save(s, k), "cancelled") }, "", 0},
		{"voided", func(s warnShop, k string) {
			o := charge(s, k)
			s.giveBack(s.owner, receipt(o), o, "void", "", false)
		}, "", 0},
		{"refunded in full", func(s warnShop, k string) {
			o := charge(s, k)
			s.giveBack(s.owner, receipt(o), o, "refund", "ab", true)
		}, "", 0},
		{"not paid, no invoice", func(s warnShop, k string) { save(s, k) }, "ab", 0},
		{"not paid, with an invoice", func(s warnShop, k string) { billed(s, k) }, "ab", 0},
		{"partly paid", func(s warnShop, k string) { _, i := billed(s, k); s.pay(s.owner, i, "card", 500) }, "ab", 500},
		{"fulfilled, not paid, no invoice", func(s warnShop, k string) { s.status(s.owner, save(s, k), "fulfilled") }, "ab", 0},
		{"fulfilled, not paid, with an invoice", func(s warnShop, k string) { o, _ := billed(s, k); s.status(s.owner, o, "fulfilled") }, "ab", 0},
		{"fulfilled, partly paid", func(s warnShop, k string) {
			o, i := billed(s, k)
			s.pay(s.owner, i, "card", 500)
			s.status(s.owner, o, "fulfilled")
		}, "ab", 500},
		{"invoice voided", func(s warnShop, k string) {
			_, i := billed(s, k)
			s.post(s.owner, "/invoices/"+i+"/status", url.Values{"status": {"void"}}, "done=void")
		}, "ab", 0},
		{"fulfilled, invoice voided", func(s warnShop, k string) {
			// Voided after the handover: an order whose invoice was voided
			// first can no longer be marked fulfilled (#1662).
			o, i := billed(s, k)
			s.status(s.owner, o, "fulfilled")
			s.post(s.owner, "/invoices/"+i+"/status", url.Values{"status": {"void"}}, "done=void")
		}, "ab", 0},
		{"charged", func(s warnShop, k string) { charge(s, k) }, "ab", 0},
		{"charged the day before", func(s warnShop, k string) {
			if _, err := pool.Exec(ctx, `UPDATE orders SET order_date = order_date - 1 WHERE id = $1`, charge(s, k)); err != nil {
				t.Fatal(err)
			}
		}, "ab", 0},
		{"charged, partly refunded", func(s warnShop, k string) {
			o := charge(s, k)
			s.giveBack(s.owner, receipt(o), o, "refund", "b", true)
		}, "a", 0},
		{"paid on its invoice, open", func(s warnShop, k string) { _, i := billed(s, k); s.pay(s.owner, i, "card", 3575) }, "ab", 0},
		{"paid on its invoice, fulfilled", func(s warnShop, k string) {
			o, i := billed(s, k)
			s.pay(s.owner, i, "card", 3575)
			s.status(s.owner, o, "fulfilled")
		}, "ab", 0},
		{"paid on its invoice, partly refunded", func(s warnShop, k string) {
			o, i := billed(s, k)
			s.pay(s.owner, i, "card", 3575)
			s.status(s.owner, o, "fulfilled")
			s.giveBack(s.owner, receipt(o), o, "refund", "b", true)
		}, "a", 0},
	}
	// What the customer really takes and pays, as the other tab sends it.
	differs := []struct {
		name  string
		truth basket
	}{
		{"more items", basket{items: "abc", method: "card"}},
		{"fewer items", basket{items: "a", method: "card"}},
		{"other items", basket{items: "ac", method: "card"}},
		{"paid another way", basket{items: "ab", method: "cash"}},
		{"a discount added", basket{items: "ab", disc: "2.00", method: "card"}},
		{"not compared", basket{items: "ab", method: "card"}},
	}

	// judge compares what one round did in the shop with the same true sale
	// in the control. An order still open is handed over first.
	judge := func(t *testing.T, before map[string]int64, order string, truth basket) (wrong []string) {
		t.Helper()
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, order).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "open" {
			shop.status(shop.owner, order, "fulfilled")
		}
		start := control.sums()
		control.sell(control.owner, control.key(), "charge", truth)
		want, got := since(start, control.sums()), since(before, shop.sums())
		if maps.Equal(want, got) {
			return nil
		}
		for k := range maps.All(want) {
			if got[k] != want[k] {
				wrong = append(wrong, fmt.Sprintf("%s changed by %d, want %d", k, got[k], want[k]))
			}
		}
		for k, v := range got {
			if _, ok := want[k]; !ok {
				wrong = append(wrong, fmt.Sprintf("%s changed by %d, want 0", k, v))
			}
		}
		return wrong
	}

	var table strings.Builder
	table.WriteString("| Recorded sale | Sent again with | Viewer | Title | Text | Button |\n|---|---|---|---|---|---|\n")
	tried := map[string]int{}
	code := regexp.MustCompile(`ORD-\d+`)
	for _, state := range states {
		for _, diff := range differs {
			for _, viewer := range []string{"owner", "member"} {
				c := shop.owner
				if viewer == "member" {
					c = shop.member
				}
				if viewer == "member" && diff.truth.disc != "" {
					continue // members can't give discounts: the form is refused
				}
				t.Run(state.name+"/"+diff.name+"/"+viewer, func(t *testing.T) {
					shop, control := shop, control
					shop.t, control.t = t, t
					before, k := shop.sums(), shop.key()
					_, _, held := shop.tills()
					state.make(shop, k)
					order := shop.order(k)
					at := receipt(order) + "?again=check"
					if diff.name != "not compared" {
						at = shop.sell(c, k, "charge", diff.truth)
					}
					title, text, href := readWarning(c.page(at))
					if title == "" {
						t.Fatalf("no warning at %s", at)
					}
					fmt.Fprintf(&table, "| %s | %s | %s | %s | %s | %s |\n", state.name, diff.name, viewer, code.ReplaceAllString(title, "ORD-x"),
						code.ReplaceAllString(strings.Join(text, " "), "ORD-x"), regexp.MustCompile(`\?id=\d+`).ReplaceAllString(href, ""))
					if state.name == "fulfilled, invoice voided" || state.left != "" && strings.HasPrefix(state.name, "fulfilled") &&
						(diff.name == "fewer items" || diff.name == "other items" || diff.name == "a discount added") {
						// The app has no way to put this right, and says so. What
						// is missing can still be rung up, but nothing false.
						all := strings.Join(text, " ")
						rest := regexp.MustCompile(`Ring up what is missing from ORD-\d+ as a new sale\.`).ReplaceAllString(all, "")
						if state.name != "fulfilled, invoice voided" && ((rest != all) != (diff.name == "other items") || !strings.Contains(all, "Don’t record any payment you didn’t take.")) {
							t.Errorf("says %q", all)
						}
						if rest = strings.Replace(rest, "Create its invoice and record on it only what", "", 1); !strings.Contains(all, "Send feedback") || warnActions.MatchString(strings.ToLower(rest)) {
							t.Errorf("says %q", all)
						}
						return
					}
					truth := diff.truth
					switch {
					case diff.name == "not compared" && strings.Contains(state.name, "partly refunded"):
						truth.items = "a" // nothing differs: the refund stands
					case diff.name == "paid another way" && state.paid > 0:
						// What was paid before was really paid, by card.
						truth.split = map[string]int64{"card": state.paid, truth.method: truth.total() - state.paid}
					}
					payment, refund, now := shop.tills()
					for _, act := range shop.follow(c, order, at, href, text, state.left, truth) {
						tried[act]++
					}
					if t.Failed() {
						t.Logf("%s %q", title, text)
						return
					}
					for _, w := range append(judge(t, before, order, truth), shop.falseMoney(payment, refund, since(held, now), truth)...) {
						t.Errorf("%s\nafter %q", w, text)
					}
				})
			}
		}
	}
	for _, act := range []string{"mark the order fulfilled", "cancel the order", "void its invoice", "remove the payments on its invoice", "create its invoice",
		"record the balance on it", "record the balance on its invoice", "correct the payment on its invoice", "void it below", "void it on its receipt",
		"refund all of it below with “Put returned items back in stock” ticked", "refund the rest below with “Put returned items back in stock” ticked",
		"refund what they are not taking below with “Put returned items back in stock” ticked",
		"refund what they are not taking on its receipt with “Put returned items back in stock” ticked",
		"ring up what is missing from ORD-x as a new sale", "ring it up as a new sale", "ring it up again as it was really paid",
		"ring up what the customer is taking as it was really paid"} {
		if tried[act] == 0 {
			t.Errorf("nothing said to %s, so it was not tried", act)
		}
	}

	// Giving back what was advised ends the warning; giving it all back
	// instead leaves the sale to be rung up (giveBack checks that for a void).
	for _, kind := range []string{"void", "refund"} {
		t.Run("fewer items, then a "+kind, func(t *testing.T) {
			shop := shop
			shop.t = t
			k := shop.key()
			o := charge(shop, k)
			at := shop.sell(shop.owner, k, "charge", basket{items: "a", method: "card"})
			after := shop.giveBack(shop.owner, at, o, kind, map[string]string{"refund": "b"}[kind], true)
			if title, _, _ := readWarning(shop.owner.page(after)); (title == "") != (kind == "refund") {
				t.Errorf("after the %s the receipt warns %q", kind, title)
			}
		})
	}

	// The judge itself: advice that is wrong, though the app accepts it.
	for _, bad := range []struct {
		name  string
		make  func(s warnShop, k string)
		text  string
		truth basket
		wrong string // the sum that must give it away
	}{
		{"a new sale for an unpaid order", func(s warnShop, k string) { save(s, k) }, "Ring it up as a new sale.", first, "stock of a"},
		{"again without giving the charge back", func(s warnShop, k string) { charge(s, k) }, "Ring it up again as it was really paid.", basket{items: "ab", method: "cash"}, "money by card"},
		{"a refund without the tick", func(s warnShop, k string) { charge(s, k) }, "Refund all of it below, then ring it up again as it was really paid.", basket{items: "ab", method: "cash"}, "stock of a"},
		{"a payment nobody made, then voided", func(s warnShop, k string) { o, _ := billed(s, k); s.status(s.owner, o, "fulfilled") },
			"Record the balance on its invoice and void it on its receipt, then ring up what the customer is taking as it was really paid.", basket{items: "a", method: "card"}, "false payment"},
		{"items refunded without the tick", func(s warnShop, k string) { charge(s, k) }, "Refund what they are not taking below.", basket{items: "a", method: "card"}, "stock of b"},
	} {
		t.Run("wrong advice/"+bad.name, func(t *testing.T) {
			before, k := shop.sums(), shop.key()
			_, _, held := shop.tills()
			bad.make(shop, k)
			order := shop.order(k)
			payment, refund, now := shop.tills()
			href := "/invoices?id=" // only what a wrong button would trip over
			if strings.Contains(bad.text, "invoice") {
				href += shop.invoice(order)
			}
			shop.follow(shop.owner, order, receipt(order), href, []string{bad.text}, "ab", bad.truth)
			if wrong := strings.Join(append(judge(t, before, order, bad.truth), shop.falseMoney(payment, refund, since(held, now), bad.truth)...), "; "); !strings.Contains(wrong, bad.wrong) {
				t.Errorf("following %q passes the books: %q", bad.text, wrong)
			}
		})
	}
	if f := os.Getenv("RECEIPT_WARNINGS"); f != "" {
		if err := os.WriteFile(f, []byte(table.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
