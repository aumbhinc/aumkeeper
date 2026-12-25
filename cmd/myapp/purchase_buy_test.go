package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

var hiddenInputRE = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// hiddenFields is what a page's hidden inputs send, after the start given.
func hiddenFields(page, from string) url.Values {
	out := url.Values{}
	for _, m := range hiddenInputRE.FindAllStringSubmatch(page[strings.Index(page, from):], -1) {
		out.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	return out
}

// TestPurchaseInOneStepEndToEnd drives /purchasing/buy (#1733) through the
// real routes as the owner of a made-up 24-hour gas station with a kitchen.
func TestPurchaseInOneStepEndToEnd(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_buy")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a, b := newAccount(t, ctx, pool, "allnight@example.test"), newAccount(t, ctx, pool, "bookshop@example.test")
	ws := a.Workspace.ID
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(u domain.User, n string) *browser {
		t.Helper()
		tok := strings.Repeat("b", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}
	}
	join := func(email, role, n string) *browser {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role); err != nil {
			t.Fatal(err)
		}
		return signIn(u, n)
	}
	owner, other := signIn(a.User, "A"), signIn(b.User, "B")
	clerk, accountant := join("clerk@example.test", "member", "C"), join("books@example.test", "accountant", "D")
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	add := func(acct domain.Account, sku, name string, price, cost float64, stock int) int {
		t.Helper()
		p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: sku, Name: name, Unit: "each",
			Price: price, Cost: cost, StockQuantity: stock, Status: domain.ProductStatusActive}, acct.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	jerky, buns, oil := add(a, "JERKY", "Beef jerky", 5, 2, 10), add(a, "BUNS", "Burger buns", 0, 1, 4), add(a, "OIL", "Fryer oil", 30, 20, 0)
	theirs := add(b, "BOOK", "Their book", 9, 4, 3)
	stock := func(id int) int { return count(`SELECT stock_quantity FROM products WHERE id = $1`, id) }
	records := func() string {
		out := ""
		for _, table := range []string{"purchase_orders", "stock_receipts", "stock_movements", "purchase_order_bills", "accounting_journals", "accounting_bill_allocations", "suppliers"} {
			out += fmt.Sprintf("%s %d ", table, count(`SELECT count(*) FROM `+table))
		}
		return out
	}
	expect := func(what, page string, want ...string) {
		t.Helper()
		page = html.UnescapeString(page)
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s lacks %q\n%s", what, w, snippet(page))
			}
		}
	}
	hasNot := func(what, page string, not ...string) {
		t.Helper()
		for _, w := range not {
			if strings.Contains(html.UnescapeString(page), w) {
				t.Errorf("%s shows %q", what, w)
			}
		}
	}
	post := func(br *browser, form url.Values, want int) string {
		t.Helper()
		rec := br.do(http.MethodPost, handlers.PurchaseBuyPath, form)
		if rec.Code != want {
			t.Fatalf("POST %v: %d %s, want %d\n%s", form, rec.Code, rec.Header().Get("Location"), want, snippet(rec.Body.String()))
		}
		if want == http.StatusSeeOther {
			return rec.Header().Get("Location")
		}
		return rec.Body.String()
	}
	form := func(fields ...string) url.Values {
		t.Helper()
		v := url.Values{"token": {formTokenRE.FindStringSubmatch(owner.page(handlers.PurchaseBuyPath))[1]}, "action": {"check"}, "supplierName": {"Night Owl Foods"},
			"item": {"Beef jerky (JERKY)", "buns", "fryer oil", "", ""}, "units": {"10", "20", "2", "", ""}, "cost": {"3.00", "1.00", "25.00", "", ""},
			"invoice": {"NO-1"}, "total": {"100.00"}, "pay": {"owed"}}
		for i := 0; i < len(fields); i += 2 {
			v[fields[i]] = strings.Split(fields[i+1], "|")
		}
		return v
	}
	confirm := func(page string) url.Values {
		v := hiddenFields(page, `<form method="post" action="/purchasing/buy">`)
		v.Set("action", "confirm")
		return v
	}

	// Owners and admins only.
	before := records()
	for who, br := range map[string]*browser{"a clerk": clerk, "an accountant": accountant} {
		if rec := br.do(http.MethodGet, handlers.PurchaseBuyPath, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s opens the form: %d", who, rec.Code)
		}
		if rec := br.do(http.MethodPost, handlers.PurchaseBuyPath, form("action", "confirm")); rec.Code != http.StatusForbidden {
			t.Errorf("%s records a purchase: %d", who, rec.Code)
		}
	}

	// The form asks for what is missing and keeps what was typed.
	for name, tc := range map[string]struct {
		form []string
		want string
	}{
		"no supplier":        {[]string{"supplierName", ""}, "Choose the supplier"},
		"unknown product":    {[]string{"item", "Moon cheese"}, "“Moon cheese” is not an active product"},
		"another's product":  {[]string{"item", "BOOK"}, "“BOOK” is not an active product"},
		"no units":           {[]string{"units", "||"}, "how many units of Beef jerky"},
		"part of a unit":     {[]string{"units", "1.5|1|1"}, "how many units of Beef jerky"},
		"no cost":            {[]string{"cost", "3.00||25.00"}, "what one unit of Burger buns cost"},
		"no product":         {[]string{"item", "jerky||oil"}, "which product line 2 is"},
		"a product twice":    {[]string{"item", "jerky|JERKY|oil"}, "Beef jerky is on more than one line"},
		"nothing arrived":    {[]string{"item", "", "units", "", "cost", ""}, "Add at least one product"},
		"a broken token":     {[]string{"token", strings.Repeat("é", 10)}, "This form expired"},
		"another alphabet":   {[]string{"token", strings.Repeat("z", 32)}, "This form expired"},
		"no total":           {[]string{"total", ""}, "The lines add up to $100.00"},
		"paid or owed":       {[]string{"pay", ""}, "Say whether the bill is paid now"},
		"an unknown account": {[]string{"pay", "999999999"}, "Choose the account you paid from"},
		"a tax setting":      {[]string{"treatment", "recoverable"}, "changed in Business settings"},
	} {
		page := post(owner, form(tc.form...), http.StatusBadRequest)
		expect(name, page, tc.want, `value="NO-1"`)
	}
	expect("61 characters", post(owner, form("invoice", strings.Repeat("9", 61)), http.StatusBadRequest), "at most 60 characters")
	expect("60 characters", post(owner, form("invoice", strings.Repeat("9", 60)), http.StatusOK), "Check this purchase")
	// More rows, without a script.
	page := post(owner, form("action", "rows"), http.StatusOK)
	if n := strings.Count(page, `name="item"`); n != 10 {
		t.Errorf("%d rows, want 10", n)
	}
	expect("more rows", page, `value="Beef jerky (JERKY)"`)
	if got := records(); got != before {
		t.Fatalf("something was recorded before confirming: %s, was %s", got, before)
	}

	// The check screen says everything and still records nothing.
	cash := count(`SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1100'`, ws)
	page = post(owner, form("pay", fmt.Sprint(cash)), http.StatusOK)
	expect("check screen", page, "Night Owl Foods (new supplier", "10 at $3.00 each", "Stock 10 → 20", "Cost was $2.00, this delivery $3.00", "60% before, 40% at this cost",
		"Nobody has counted this product yet. After this its stock will read 2: only what arrives now", "A bill of $100.00 from Night Owl Foods, invoice NO-1", "The bill and the payment are dated today, "+config.BusinessDate(time.Now(), config.Location()).Format("Jan 2, 2006"), "A payment of $100.00 from Cash on hand")
	hasNot("the form", owner.page(handlers.PurchaseBuyPath), "data-sum")
	hasNot("check screen", page, "more than the products", "less than the products", "already recorded")
	if got := records(); got != before {
		t.Fatalf("checking recorded something: %s, was %s", got, before)
	}
	// Going back keeps it all.
	edit := confirm(page)
	edit.Set("action", "edit")
	expect("back to the form", post(owner, edit, http.StatusOK), `value="Beef jerky (JERKY)"`, `value="Fryer oil (OIL)"`, `value="100.00"`, `value="NO-1"`, fmt.Sprintf(`<option value="%d" selected>`, cash))

	paid := confirm(page)
	loc := post(owner, paid, http.StatusSeeOther)
	if !strings.HasSuffix(loc, "?done=boughtPaid") {
		t.Fatalf("confirmed: %s", loc)
	}
	expect("the order", owner.page(loc), "Purchase recorded", "Night Owl Foods", "Bought without an order", "Invoice NO-1", "Received", "$100.00")
	if stock(jerky) != 20 || stock(buns) != 24 || stock(oil) != 2 {
		t.Errorf("stock %d %d %d", stock(jerky), stock(buns), stock(oil))
	}
	hasNot("product page", owner.page("/products/"+itoa(oil)), "Not counted yet")
	after := records()
	if loc := post(owner, paid, http.StatusSeeOther); !strings.HasSuffix(loc, "?done=boughtDup") || records() != after {
		t.Errorf("sent twice: %s, %s, want %s", loc, records(), after)
	}
	expect("the supplier", owner.page("/purchasing"), "Night Owl Foods", "Nothing owed")

	// A repeated invoice number can't be confirmed, not even by a page that
	// still offers it: nothing would take the goods out again.
	was := records()
	page = post(owner, form(), http.StatusOK)
	expect("a repeated invoice", page, "is already recorded on", "PO-0001", "This can't be confirmed", "Go back and change it")
	hasNot("a repeated invoice", page, `value="confirm"`)
	expect("confirmed anyway", post(owner, confirm(page), http.StatusConflict), "so this purchase wasn't recorded", "PO-0001")
	if records() != was || stock(jerky) != 20 {
		t.Errorf("a repeated invoice recorded %s, was %s; stock %d", records(), was, stock(jerky))
	}

	// An order left behind by a purchase that was cut off before anything was
	// received, entered again on a new form: the first form receives nothing.
	left := confirm(post(owner, form("invoice", "NO-L"), http.StatusOK))
	leftOrder, err := repository.CreatePurchaseOrder(ctx, pool, ws, repository.PurchaseOrderInput{SupplierID: int64(count(`SELECT id FROM suppliers WHERE workspace_id = $1`, ws)),
		Key: "buy-ord-" + left.Get("token"), Lines: []repository.POLineInput{{ProductID: jerky, Units: 10, UnitCostCents: 300}, {ProductID: buns, Units: 20, UnitCostCents: 100}, {ProductID: oil, Units: 2, UnitCostCents: 2500}}}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	if loc := post(owner, confirm(post(owner, form("invoice", "NO-L"), http.StatusOK)), http.StatusSeeOther); !strings.HasSuffix(loc, "?done=boughtOwed") {
		t.Fatalf("entered again: %s", loc)
	}
	entered := count(`SELECT max(id) FROM purchase_orders WHERE workspace_id = $1`, ws)
	was = records()
	page = post(owner, left, http.StatusConflict)
	expect("the first form again", page, "already recorded on another order, so nothing was received", fmt.Sprintf(`href="/purchasing/orders/%d"`, entered),
		fmt.Sprintf(`href="/purchasing/orders/%d"`, leftOrder.ID), "on which nothing was received", "open it and cancel it")
	hasNot("the first form again", page, `value="confirm"`, "Record a supplier bill", "Confirming adds")
	if records() != was || stock(jerky) != 30 {
		t.Errorf("the first form again recorded %s, was %s; stock %d", records(), was, stock(jerky))
	}

	// Closed books: the goods are in, neither bill nor payment is, and the
	// order page takes it from there.
	lock := repository.NewBooksLock(repos)
	today := config.BusinessDate(time.Now(), config.Location())
	if err := lock.Close(ctx, ws, a.User.ID, today); err != nil {
		t.Fatal(err)
	}
	page = post(owner, form("invoice", "NO-2", "pay", fmt.Sprint(cash)), http.StatusOK)
	second := confirm(page)
	page = post(owner, second, http.StatusConflict)
	expect("the bill refused", page, "The products are in stock, but the bill wasn't recorded: your books are closed", "The payment wasn't recorded either.",
		"Record a supplier bill", `name="amount" inputmode="decimal" value="100.00"`)
	if stock(jerky) != 40 {
		t.Errorf("stock %d, want 40", stock(jerky))
	}
	expect("its number again", post(owner, form("invoice", "no-2"), http.StatusOK), "came with", "PO-0004", "has no bill yet", "This can't be confirmed")
	unbilled := count(`SELECT max(id) FROM purchase_orders WHERE workspace_id = $1`, ws)
	if err := lock.Reopen(ctx, ws, a.User.ID, time.Time{}, "Closed too early"); err != nil {
		t.Fatal(err)
	}
	// Received, and its number billed on another order meanwhile: the page
	// warns of stock counted twice and doesn't ask for the bill again.
	if _, err := pool.Exec(ctx, `UPDATE purchase_order_bills SET invoice_ref = 'NO-2' WHERE workspace_id = $1 AND po_id = $2`, ws, entered); err != nil {
		t.Fatal(err)
	}
	twice := post(owner, second, http.StatusConflict)
	expect("in stock twice", twice, "it is now in stock twice, and its bill must not be recorded again")
	hasNot("in stock twice", twice, "Record what is missing below")
	if _, err := pool.Exec(ctx, `UPDATE purchase_order_bills SET invoice_ref = 'NO-L' WHERE workspace_id = $1 AND po_id = $2`, ws, entered); err != nil {
		t.Fatal(err)
	}
	order := fmt.Sprintf("/purchasing/orders/%d", unbilled)
	if rec := owner.do(http.MethodPost, order, url.Values{"action": {"bill"}, "token": {formTokenRE.FindStringSubmatch(page)[1]}, "amount": {"100.00"}, "invoice": {"NO-2"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("billing it on the order page: %d", rec.Code)
	}
	expect("owed", owner.page("/purchasing"), "$200.00 owed")

	// A bill above the products has to be explained.
	page = post(owner, form("total", "105.00", "invoice", "NO-3"), http.StatusOK)
	expect("a delivery charge", page, "The bill is $5.00 more than the products", `name="ahead"`)
	form3 := confirm(page)
	was = records()
	expect("not explained", post(owner, form3, http.StatusConflict), "so nothing was recorded")
	form3.Set("ahead", "yes")
	expect("no reason", post(owner, form3, http.StatusBadRequest), "Say why")
	if records() != was {
		t.Error("an unexplained bill recorded something")
	}
	form3.Set("aheadReason", "Delivery charge")
	if loc := post(owner, form3, http.StatusSeeOther); !strings.HasSuffix(loc, "?done=boughtOwed") {
		t.Errorf("explained: %s", loc)
	}
	expect("a smaller bill", post(owner, form("total", "90.00", "invoice", "NO-4"), http.StatusOK), "The bill is $10.00 less than the products")

	// Another business can use neither the supplier nor the products, by
	// name or by id, and its attempt leaves both businesses as they were.
	was = records()
	supplier := count(`SELECT id FROM suppliers WHERE workspace_id = $1`, ws)
	forged := form("action", "confirm", "supplierName", "", "supplier", fmt.Sprint(supplier))
	delete(forged, "item")
	forged["product"], forged["units"], forged["cost"] = []string{itoa(theirs)}, []string{"1"}, []string{"100.00"}
	expect("another business's supplier", post(other, forged, http.StatusBadRequest), "Choose one of your current suppliers")
	forged.Set("supplier", "")
	forged.Set("supplierName", "Our Own Supplier")
	forged.Set("product", itoa(jerky))
	page = post(other, forged, http.StatusBadRequest)
	expect("another business's product", page, "not an active product")
	hasNot("another business", page, "Beef jerky", "Night Owl")
	forged.Set("product", itoa(theirs))
	forged.Set("pay", fmt.Sprint(cash))
	expect("another business's account", post(other, forged, http.StatusBadRequest), "Choose the account")
	if records() != was {
		t.Errorf("another business recorded %s, was %s", records(), was)
	}

	// An invoice Aum read opens the form filled in and records nothing.
	page = post(owner, url.Values{"action": {"open"}, "from": {"invoice"}, "supplierName": {"night owl foods"}, "invoice": {"NO-9"}, "total": {"49.99"},
		"product": {itoa(jerky), itoa(theirs)}, "units": {"24", "1"}, "cost": {"2.0833", "4.0000"}, "left": {"MYSTERY <b>BOX</b>"}, "pay": {"owed"}, "ahead": {"yes"}}, http.StatusOK)
	expect("from an invoice", page, "Aum filled this in", "MYSTERY <b>BOX</b>", "no longer active in your catalog", `value="Beef jerky (JERKY)"`, `value="2.08"`, `value="49.99"`, `value="NO-9"`, "rounded to $2.08",
		fmt.Sprintf(`<option value="%d" selected>Night Owl Foods`, supplier))
	hasNot("from an invoice", page, "Their book", "BOOK")
	if strings.Contains(page, "<b>BOX") {
		t.Error("an invoice line is not escaped")
	}
	page = post(owner, url.Values{"action": {"open"}, "from": {"invoice"}, "supplierName": {"New Dairy"}, "product": {itoa(jerky)}, "units": {"1"}, "cost": {"1.0000"}, "total": {""}}, http.StatusOK)
	hasNot("an invoice without a total", page, "data-sum=")
	if records() != was {
		t.Error("opening an invoice recorded something")
	}

	// A name pasted with a no-break space survives the form Aum filled in,
	// and going back from the check screen. Retyped, the row is what it says.
	if _, err := pool.Exec(ctx, `UPDATE products SET name = $2 WHERE id = $1`, buns, "Burger\u00a0Buns"); err != nil {
		t.Fatal(err)
	}
	page = post(owner, url.Values{"action": {"open"}, "supplierName": {"Night Owl Foods"}, "product": {itoa(buns)}, "units": {"3"}, "cost": {"1.0000"}, "total": {"3.00"}}, http.StatusOK)
	expect("a pasted name", page, fmt.Sprintf(`name="product" value="%d"`, buns))
	row := form("supplierName", "", "supplier", fmt.Sprint(supplier), "product", itoa(buns), "item", "Burger\u00a0Buns (BUNS)", "units", "3", "cost", "1.00", "total", "3.00", "invoice", "NO-9")
	expect("a pasted name checked", post(owner, row, http.StatusOK), "Check this purchase", "3 at $1.00 each")
	row.Set("item", "jerky")
	page = post(owner, row, http.StatusOK)
	expect("a retyped row", page, "Beef jerky")
	hasNot("a retyped row", page, "Burger")
	row.Set("product", itoa(theirs))
	row.Set("item", "Their book (BOOK)")
	expect("another business's id in a row", post(owner, row, http.StatusBadRequest), "is not an active product")

	// An archived supplier's name doesn't make a second one.
	if rec := owner.do(http.MethodPost, fmt.Sprintf("/purchasing/suppliers/%d/archive", supplier), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("archive: %d", rec.Code)
	}
	for _, action := range []string{"check", "confirm"} {
		expect("an archived supplier, "+action, post(owner, form("action", action, "supplierName", "night owl  foods"), http.StatusBadRequest), "You archived a supplier called night owl foods. Restore it from Suppliers")
	}
	if records() != was {
		t.Errorf("checking recorded something: %s, was %s", records(), was)
	}

	// The books balance and every product's stock is the sum of its movements.
	if n := count(`SELECT count(*) FROM (SELECT journal_id FROM accounting_lines GROUP BY journal_id HAVING SUM(debit_cents) <> SUM(credit_cents)) x`); n != 0 {
		t.Errorf("%d journals do not balance", n)
	}
	if n := count(`SELECT count(*) FROM products p WHERE stock_quantity <> COALESCE((SELECT SUM(change) FROM stock_movements m WHERE m.product_id = p.id), 0)`); n != 0 {
		t.Errorf("%d products' stock is not the sum of their movements", n)
	}
}
