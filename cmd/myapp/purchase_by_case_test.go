package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestBuyAndOrderByTheCase fills in the purchase and order forms with cases
// (#1743) through the real routes, for a made-up corner shop.
func TestBuyAndOrderByTheCase(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_by_case")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a, b := newAccount(t, ctx, pool, "corner@example.test"), newAccount(t, ctx, pool, "elsewhere@example.test")
	ws := a.Workspace.ID
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(u domain.User, n string) *browser {
		t.Helper()
		tok := strings.Repeat("k", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}
	}
	books, err := accounts.UpsertUser(ctx, "books@corner.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'accountant')`, ws, books.ID); err != nil {
		t.Fatal(err)
	}
	owner, other, accountant := signIn(a.User, "A"), signIn(b.User, "B"), signIn(books, "C")
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	add := func(sku, name string, cost float64, stock int) int {
		t.Helper()
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: name, Unit: "each", Price: 5, Cost: cost, StockQuantity: stock, Status: domain.ProductStatusActive}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	soda, gum, water := add("SODA", "Ginger soda", 2, 10), add("GUM", "Mint gum", 1, 5), add("WATER", "Spring water", 0, 0)
	s, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: "Corner Wholesale"}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	supplier := fmt.Sprint(s.ID)
	stock := func(id int) int { return count(`SELECT stock_quantity FROM products WHERE id = $1`, id) }
	records := func() string {
		out := ""
		for _, table := range []string{"purchase_orders", "purchase_order_lines", "stock_receipts", "purchase_order_bills", "accounting_journals", "product_packs"} {
			out += fmt.Sprintf("%s %d ", table, count(`SELECT count(*) FROM `+table))
		}
		return out
	}
	expect := func(what, page string, wants ...string) {
		t.Helper()
		page = html.UnescapeString(page)
		for _, want := range wants {
			if !strings.Contains(page, want) {
				t.Errorf("%s lacks %q\n%s", what, want, snippet(page))
			}
		}
	}
	hasNot := func(what, page string, nots ...string) {
		t.Helper()
		for _, not := range nots {
			if strings.Contains(html.UnescapeString(page), not) {
				t.Errorf("%s shows %q", what, not)
			}
		}
	}
	keys := 0
	key := func() string { keys++; return fmt.Sprintf("%032x", keys) }
	post := func(br *browser, path string, form url.Values, want int) string {
		t.Helper()
		rec := br.do(http.MethodPost, path, form)
		if rec.Code != want {
			t.Fatalf("POST %s %v: %d %s, want %d\n%s", path, form, rec.Code, rec.Header().Get("Location"), want, snippet(rec.Body.String()))
		}
		if want == http.StatusSeeOther {
			return rec.Header().Get("Location")
		}
		return rec.Body.String()
	}
	buy := func(action, invoice, total string, rows ...[4]string) url.Values {
		v := url.Values{"token": {key()}, "action": {action}, "supplier": {supplier}, "invoice": {invoice}, "total": {total}, "pay": {"owed"}}
		for _, r := range rows {
			for i, name := range []string{"item", "units", "caseUnits", "cost"} {
				v.Add(name, r[i])
			}
		}
		return v
	}
	confirm := func(page string) url.Values {
		v := hiddenFields(page, `<form method="post" action="/purchasing/buy">`)
		v.Set("action", "confirm")
		return v
	}
	const path = handlers.PurchaseBuyPath

	// The name the release before this one refuses, on the page itself.
	orderForm := owner.page("/purchasing")
	if n, rows := strings.Count(orderForm, `<input name="caseUnits"`), strings.Count(orderForm, `<input name="units"`); n == 0 || n != rows {
		t.Errorf("the order form has %d caseUnits fields on %d lines", n, rows)
	}

	// Sizes that can't be, on both forms: nothing is saved.
	before := records()
	for _, bad := range []struct{ units, size, want string }{
		{"2", "0", "how many units are in a case"}, {"2", "-3", "how many units are in a case"}, {"2", "abc", "how many units are in a case"},
		{"2", "100001", "how many units are in a case"}, {"101", "100000", "too many units"}, {"2.5", "12", "above zero"}, {"2 cases", "", "above zero"},
	} {
		for _, action := range []string{"check", "confirm"} {
			page := post(owner, path, buy(action, "BAD", "50.00", [4]string{"SODA", bad.units, bad.size, "25.00"}), http.StatusBadRequest)
			expect(action+" "+bad.units+" of "+bad.size, page, bad.want, `value="BAD"`)
		}
		page := post(owner, "/purchasing/orders", url.Values{"token": {key()}, "supplier": {supplier}, "product": {itoa(soda)}, "units": {bad.units}, "caseUnits": {bad.size}, "cost": {"25.00"}}, http.StatusBadRequest)
		if bad.want == "above zero" {
			bad.want = "units above zero"
		}
		expect("an order of "+bad.units+" of "+bad.size, page, bad.want)
	}
	// By the case and loose: an order holds a product once.
	page := post(owner, path, buy("check", "BAD", "57.50", [4]string{"SODA", "2", "12", "25.00"}, [4]string{"SODA", "3", "", "2.50"}), http.StatusBadRequest)
	expect("cases and loose units", page, "Ginger soda is on two lines with different case sizes", "a separate purchase, with its share of the bill and the invoice number with -2 after it.")
	page = post(owner, "/purchasing/orders", url.Values{"token": {key()}, "supplier": {supplier}, "product": {itoa(soda), itoa(soda)}, "units": {"2", "3"}, "caseUnits": {"12", ""}, "cost": {"25.00", "2.50"}}, http.StatusBadRequest)
	expect("an order of cases and loose units", page, "A product is on two lines with different case sizes", "a separate order.")
	for size, want := range map[string]string{"12": "Check its cases and what one case cost.", "": "Check its units and what one unit cost."} {
		page := post(owner, path, buy("check", "BAD", "50.00", [4]string{"SODA", "200000", size, "900000000.00"}), http.StatusBadRequest)
		expect("a cost out of range with size "+size, page, "The cost of Ginger soda is too large. "+want)
	}
	if got := records(); got != before {
		t.Fatalf("a refused form recorded %s, was %s", got, before)
	}

	// The issue's invoice: 2 cases of 12 at $25.00, $50.00.
	form := buy("check", "CW-1", "50.00", [4]string{"SODA", "2", "12", "25.00"})
	form.Set("action", "rows")
	expect("more rows", post(owner, path, form, http.StatusOK), `name="caseUnits" inputmode="numeric" value="12"`)
	form.Set("action", "check")
	page = post(owner, path, form, http.StatusOK)
	expect("check screen", page, "SODA · 2 cases of 12 (24 units) at $25.00 a case, $2.0833 a unit", "Stock 10 → 34",
		"Cost was $2.00, this delivery $2.0833 a unit. Margin at the $5.00 price: 60% before, 58% at this cost", "A bill of $50.00")
	hasNot("check screen", page, "more than the products", "less than the products", `name="ahead"`)
	back := confirm(page)
	back.Set("action", "edit")
	expect("back to the form", post(owner, path, back, http.StatusOK), `name="units" inputmode="numeric" value="2"`, `value="12"`, `value="25.00"`)
	sent := confirm(page)
	// The name the release before this one refuses, for every line.
	if got := sent["caseUnits"]; len(got) != 1 || got[0] != "12" {
		t.Errorf("the check screen sends the case size as %q", got)
	}
	order := post(owner, path, sent, http.StatusSeeOther)
	if !strings.HasSuffix(order, "?done=boughtOwed") || stock(soda) != 34 {
		t.Errorf("confirmed: %s, stock %d", order, stock(soda))
	}
	if n := count(`SELECT count(*) FROM purchase_order_bills WHERE cents = 5000 AND ahead_cents = 0`); n != 1 {
		t.Errorf("%d bills of $50.00 that are not ahead", n)
	}
	expect("the order", owner.page(order), "2 cases of 12 (24 units) at $25.00 a case", "<span>Not billed yet</span>$0.00")
	expect("the supplier", owner.page("/purchasing/suppliers/"+supplier), "<span>Not billed yet</span>$0.00")
	expect("what you owe", owner.page("/purchasing/payables"), "$50.00")

	// Once per form, and only as it was: another case size is refused.
	was := records()
	if loc := post(owner, path, sent, http.StatusSeeOther); !strings.HasSuffix(loc, "?done=boughtDup") {
		t.Errorf("sent twice: %s", loc)
	}
	for _, size := range []string{"6", ""} {
		sent.Set("caseUnits", size)
		expect("sent again with a case size of "+size, post(owner, path, sent, http.StatusConflict), "already recorded the purchase below, with other details")
	}
	if records() != was || stock(soda) != 34 {
		t.Errorf("sent again: %s, was %s; stock %d", records(), was, stock(soda))
	}

	// The banner of an order's receipt, on the product's page.
	receipt := count(`SELECT id FROM stock_receipts WHERE product_id = $1`, soda)
	expect("the product page", owner.page(fmt.Sprintf("/products/%d?msg=received&receipt=%d", soda, receipt)), "(2 × Case of 12)")

	// Cases beside single units, one given as a case of 1; a cost that is the
	// same by the unit is no change; and a product nobody counted.
	page = post(owner, path, buy("check", "CW-2", "46.00", [4]string{"GUM", "3", "12", "12.00"}, [4]string{"WATER", "1", "24", "6.00"}, [4]string{"SODA", "2", "1", "2.00"}), http.StatusOK)
	expect("a mixed purchase", page, "GUM · 3 cases of 12 (36 units) at $12.00 a case, $1.00 a unit", "Stock 5 → 41", "WATER · 1 case of 24 (24 units) at $6.00 a case, $0.25 a unit",
		"its stock will read 24", "SODA · 2 at $2.00 each", "Stock 34 → 36")
	hasNot("a mixed purchase", page, "Cost was $1.00")
	mixed := confirm(page)
	if got := mixed["caseUnits"]; !slices.Equal(got, []string{"12", "24", ""}) {
		t.Errorf("the check screen sends the case sizes as %q", got)
	}
	post(owner, path, mixed, http.StatusSeeOther)
	// Sent again when it can no longer be read, it still shows its purchase.
	mixed["caseUnits"] = []string{"0", "24", ""}
	expect("sent again with a broken size", post(owner, path, mixed, http.StatusConflict), "This form already recorded the purchase below", "3 cases of 12 (36 units)")
	if stock(gum) != 41 || stock(water) != 24 || stock(soda) != 36 {
		t.Errorf("mixed purchase: stock %d %d %d", stock(gum), stock(water), stock(soda))
	}

	// From an invoice Aum read: the case as printed; a case cost in parts of
	// a cent, or a size that isn't one, is left out and listed.
	was = records()
	page = post(owner, path, url.Values{"action": {"open"}, "from": {"invoice"}, "supplierName": {"Corner Wholesale"}, "invoice": {"CW-3"}, "total": {"50.00"},
		"product": {itoa(soda), itoa(gum), itoa(water)}, "units": {"2", "3", "1"}, "caseUnits": {"12", "12", "-4"}, "cost": {"25.0000", "8.3333", "6.0000"}, "left": {"MYSTERY BOX"}}, http.StatusOK)
	expect("from an invoice", page, `value="Ginger soda (SODA)"`, `value="2"`, `name="caseUnits" inputmode="numeric" value="12"`, `value="25.00"`, "MYSTERY BOX",
		"Mint gum (GUM): the cost of one case isn't in whole cents", "Spring water (WATER): how many are in a case isn't clear")
	hasNot("from an invoice", page, `list="pb-products" value="Mint gum (GUM)"`, "8.33", "rounded")
	if records() != was {
		t.Error("opening an invoice recorded something")
	}
	opened := hiddenFields(page, `id="pb-form"`)
	opened.Del("product")
	for name, v := range buy("check", "CW-3", "50.00", [4]string{"Ginger soda (SODA)", "2", "12", "25.00"}) {
		if name != "token" {
			opened[name] = v
		}
	}
	page = post(owner, path, opened, http.StatusOK)
	hasNot("the invoice checked", page, "more than the products", "less than the products")
	post(owner, path, confirm(page), http.StatusSeeOther)
	if stock(soda) != 60 {
		t.Errorf("after the invoice: stock %d, want 60", stock(soda))
	}

	// The cost on file is whole cents, so the same case price again is no
	// change, whichever way it rounded. A cent more or less is one.
	for _, tc := range []struct {
		onFile, units, size, cost, total string
		change                           string // "" when none
		warn                             bool
	}{
		{"2.08", "2", "12", "25.00", "50.00", "", false},
		{"2.86", "3", "7", "19.99", "59.97", "", false},
		{"2.07", "2", "12", "25.00", "50.00", "Cost was $2.07, this delivery $2.0833 a unit.", true},
		{"2.09", "2", "12", "25.00", "50.00", "Cost was $2.09, this delivery $2.0833 a unit.", false},
		{"2.08", "2", "12", "26.00", "52.00", "Cost was $2.08, this delivery $2.1667 a unit.", true},
		{"2.08", "2", "1", "2.09", "4.18", "Cost was $2.08, this delivery $2.09.", true},
	} {
		if _, err := pool.Exec(ctx, `UPDATE products SET cost = $2::numeric WHERE id = $1`, soda, tc.onFile); err != nil {
			t.Fatal(err)
		}
		page := post(owner, path, buy("check", "CW-8", tc.total, [4]string{"SODA", tc.units, tc.size, tc.cost}), http.StatusOK)
		what := fmt.Sprintf("%s of %s at %s with %s on file", tc.units, tc.size, tc.cost, tc.onFile)
		if tc.change == "" {
			hasNot(what, page, "Cost was", `class="pb-warn"`)
			continue
		}
		expect(what, page, tc.change)
		if got := strings.Contains(page, `class="pb-warn"`); got != tc.warn {
			t.Errorf("%s: warns %v, want %v", what, got, tc.warn)
		}
	}

	// An order by the case, and a single unit beside it.
	expect("the order form", owner.page("/purchasing"), "Units in a case", "the cost is the cost of one case")
	newOrder := url.Values{"token": {key()}, "supplier": {supplier}, "product": {itoa(soda), itoa(gum), ""}, "units": {"2", "4", ""}, "caseUnits": {"12", "", ""}, "cost": {"25.00", "1.50", ""}}
	orderKey := newOrder.Get("token")
	loc := post(owner, "/purchasing/orders", newOrder, http.StatusSeeOther)
	if again := post(owner, "/purchasing/orders", newOrder, http.StatusSeeOther); again != loc {
		t.Errorf("the same order form made %s and %s", loc, again)
	}
	newOrder["caseUnits"] = []string{"0", "", ""}
	if again := post(owner, "/purchasing/orders", newOrder, http.StatusSeeOther); again != loc {
		t.Errorf("the same order form with a broken size went to %s, want %s", again, loc)
	}
	newOrder["caseUnits"] = []string{"12", "", ""}
	orderPath, _, _ := strings.Cut(loc, "?")
	expect("the new order", owner.page(orderPath), "$56.00 at the agreed costs", "2 cases of 12 (24 units) at $25.00 a case", "GUM · $1.50 each")
	post(owner, orderPath, url.Values{"action": {"approve"}}, http.StatusSeeOther)
	line := count(`SELECT l.id FROM purchase_order_lines l JOIN purchase_orders o ON o.id = l.po_id WHERE l.product_id = $1 ORDER BY l.id DESC LIMIT 1`, soda)
	receive := url.Values{"action": {"receive"}, "token": {key()}, fmt.Sprintf("recv-%d", line): {"1"}}
	was = records()
	post(other, orderPath, receive, http.StatusNotFound)
	post(accountant, orderPath, receive, http.StatusForbidden)
	if records() != was {
		t.Error("someone else received the order")
	}
	post(owner, orderPath, receive, http.StatusSeeOther)
	if stock(soda) != 72 {
		t.Errorf("one case received: stock %d, want 72", stock(soda))
	}

	// Another business and an accountant, on both forms.
	was = records()
	post(accountant, path, buy("confirm", "X", "50.00", [4]string{"SODA", "2", "12", "25.00"}), http.StatusForbidden)
	expect("another business", post(other, path, buy("confirm", "X", "50.00", [4]string{"SODA", "2", "12", "25.00"}), http.StatusBadRequest), "Choose one of your current suppliers")
	newOrder.Set("token", key())
	post(accountant, "/purchasing/orders", newOrder, http.StatusForbidden)
	post(other, "/purchasing/orders", newOrder, http.StatusBadRequest)
	theirs := buy("confirm", "X", "50.00")
	theirs.Set("supplier", "")
	theirs.Set("supplierName", "Their supplier")
	theirs["product"], theirs["units"], theirs["caseUnits"], theirs["cost"] = []string{itoa(soda)}, []string{"2"}, []string{"12"}, []string{"25.00"}
	expect("another business's product", post(other, path, theirs, http.StatusBadRequest), "not an active product")
	if records() != was || stock(soda) != 72 {
		t.Errorf("refused people recorded %s, was %s", records(), was)
	}

	// The same form keys from another business: refused and shown nothing.
	sent["caseUnits"] = []string{"12"}
	sent.Del(render.BusinessField) // it alone would be refused before the handler
	newOrder.Set("token", orderKey)
	for to, form := range map[string]url.Values{path: sent, "/purchasing/orders": newOrder} {
		rec := other.do(http.MethodPost, to, form)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
			t.Errorf("another business with the same key on %s: %d %q", to, rec.Code, rec.Header().Get("Location"))
		}
		hasNot("another business with the same key on "+to, rec.Body.String(), "PO-0", "Corner Wholesale", "Ginger soda")
	}
	if records() != was {
		t.Errorf("another business with the same keys recorded %s, was %s", records(), was)
	}

	// Blank and 1 on the order form are single units.
	for _, size := range []string{"", "1"} {
		loc := post(owner, "/purchasing/orders", url.Values{"token": {key()}, "supplier": {supplier}, "product": {itoa(gum)}, "units": {"3"}, "caseUnits": {size}, "cost": {"1.50"}}, http.StatusSeeOther)
		if n := count(`SELECT pack_units FROM purchase_order_lines ORDER BY id DESC LIMIT 1`); n != 1 {
			t.Errorf("an order with a case size of %q has pack_units %d", size, n)
		}
		page := owner.page(loc)
		expect("an order with a case size of "+size, page, "GUM · $1.50 each", "<span>Ordered</span>3</div>")
	}

	if n := count(`SELECT count(*) FROM product_packs`); n != 0 {
		t.Errorf("buying by the case made %d packs the shop sells", n)
	}
	if found, err := repository.InventoryDiscrepancies(ctx, pool, ws); err != nil || len(found) != 0 {
		t.Errorf("discrepancies %+v, %v", found, err)
	}
	if n := count(`SELECT count(*) FROM (SELECT journal_id FROM accounting_lines GROUP BY journal_id HAVING SUM(debit_cents) <> SUM(credit_cents)) x`); n != 0 {
		t.Errorf("%d journals do not balance", n)
	}
}
