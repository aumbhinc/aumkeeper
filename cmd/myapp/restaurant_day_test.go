package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A day at a gas station with a kitchen, through the real pages (#1158,
// #1417): dishes and canned drinks in one basket, at the counter and online;
// a refund, a void and a dish that sells out; food bought at the store. At
// the end the stock, the double-entry books, the Ledger and the business
// summary each say what they should, and no more.
func TestRestaurantDay(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_restaurant_day")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	acct := newAccount(t, ctx, pool, "kitchen@example.test")
	ws := acct.Workspace.ID
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &sentMail{}), false)
	token := strings.Repeat("r", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	owner := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	post := func(what, path string, form url.Values, want string) string {
		t.Helper()
		rec := owner.do(http.MethodPost, path, form)
		at := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(at, want) {
			t.Fatalf("%s: status %d to %q\n%.1500s", what, rec.Code, at, rec.Body.String())
		}
		return at
	}
	number := func(q string, args ...any) (n int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, append([]any{ws}, args...)...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	add := func(form url.Values) int {
		t.Helper()
		form.Set("status", "active")
		post("add "+form.Get("name"), "/addproduct", form, "/")
		return int(number(`SELECT id FROM products WHERE workspace_id = $1 AND name = $2`, form.Get("name")))
	}
	meal := add(url.Values{"name": {"Chicken meal"}, "price": {"10.00"}, "cost": {"3.00"}, "madeToOrder": {"1"}})
	cola := add(url.Values{"name": {"Cola"}, "price": {"2.00"}, "cost": {"1.00"}, "stockQuantity": {"20"}})
	id := strconv.Itoa
	post("tax", "/addorder/tax", url.Values{"rate": {"10"}}, "/")

	sales := 0
	basket := func(items map[int]int) url.Values {
		form := url.Values{"customer": {"walkin"}, "action": {"charge"}}
		for _, product := range []int{meal, cola} {
			if n := items[product]; n > 0 {
				form.Add("product", id(product))
				form.Add("quantity", id(n))
				form.Add("discount", "")
				form.Add("pack", "")
			}
		}
		return form
	}
	sell := func(items map[int]int, method, amount, discount string) int {
		t.Helper()
		sales++
		form := basket(items)
		form.Set("token", strings.Repeat("s", 20)+id(100+sales))
		form.Set("payMethod", method)
		form.Set("payAmount", amount)
		form.Set("orderDiscount", discount)
		at := post("sale", "/addorder", form, "/orders/")
		n, err := strconv.Atoi(strings.Split(strings.TrimPrefix(at, "/orders/"), "/")[0])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// reverse goes through the review step a person sees.
	reverse := func(order int, form url.Values) {
		t.Helper()
		path := "/orders/" + id(order) + "/receipt"
		form.Set("reason", "Test")
		form.Set("token", "reversal-token-"+id(order))
		review := owner.do(http.MethodPost, path, form)
		m := regexp.MustCompile(`name="confirmation" value="([^"]+)"`).FindStringSubmatch(review.Body.String())
		if m == nil {
			t.Fatalf("no review of the reversal: %d", review.Code)
		}
		form.Set("confirmation", m[1])
		post("reversal", path, form, path)
	}
	line := func(order, product int) string {
		t.Helper()
		return strconv.FormatInt(number(`SELECT i.id FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1 AND o.id = $2 AND i.product_id = $3`, order, product), 10)
	}

	// Counter: two meals and three colas, $26 less 10%, plus 10% tax.
	first := sell(map[int]int{meal: 2, cola: 3}, "cash", "25.74", "10%")
	// One meal and one cola come back.
	reverse(first, url.Values{"kind": {"refund"}, "quantity-" + line(first, meal): {"1"}, "restock-" + line(first, meal): {"1"},
		"quantity-" + line(first, cola): {"1"}, "restock-" + line(first, cola): {"1"}})
	// A sale rung up by mistake.
	reverse(sell(map[int]int{meal: 1, cola: 1}, "card", "13.20", ""), url.Values{"kind": {"void"}})

	// Online: the same basket, picked up and paid at the counter.
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "kitchen-day", DisplayName: "Kitchen", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for product, cents := range map[int]int64{meal: 1000, cola: 200} {
		if err := repository.SaveOnlinePublishing(ctx, pool, ws, product, repository.OnlinePublishing{Published: true, PriceCents: cents, Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	const store = "/shop/kitchen-day"
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	order := func(want int) {
		t.Helper()
		m := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page(store + "/cart/checkout"))
		if m == nil {
			t.Fatal("checkout has no quote")
		}
		form := url.Values{"quote": {html.UnescapeString(m[1])}, "name": {"Guest"}, "email": {"guest@example.test"}, "phone": {"555-0100"}}
		req := httptest.NewRequest(http.MethodPost, "https://app.test"+store+"/cart/checkout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("online order: %d, want %d", rec.Code, want)
		}
	}
	fill := url.Values{"qty_" + id(meal): {"1"}, "qty_" + id(cola): {"2"}}
	if rec := shopper.do(http.MethodPost, store+"/cart", fill); rec.Code != http.StatusOK {
		t.Fatalf("cart: %d", rec.Code)
	}
	order(http.StatusCreated)
	online := int(number(`SELECT max(id) FROM orders WHERE workspace_id = $1`))
	event := 0
	step := func(form url.Values) {
		t.Helper()
		event++
		form.Set("version", strconv.FormatInt(number(`SELECT COALESCE((SELECT version FROM pickup_workflows w JOIN orders o ON o.id = w.order_id WHERE o.workspace_id = $1 AND o.id = $2), 0)`, online), 10))
		form.Set("event", "restaurant-day-event-"+id(event))
		if at := post("pickup "+form.Get("action"), handlers.PickupQueuePath+"/"+id(online), form, handlers.PickupQueuePath); strings.Contains(at, "notice=changed") {
			t.Fatalf("pickup %s was refused", form.Get("action"))
		}
	}
	step(url.Values{"action": {"accept"}, "estimate": {"10"}})
	step(url.Values{"action": {"prepare"}})
	step(url.Values{"action": {"ready"}})
	due := number(`SELECT (total * 100)::bigint FROM orders WHERE workspace_id = $1 AND id = $2`, online)
	step(url.Values{"action": {"paid"}, "method": {"cash"}, "due": {strconv.FormatInt(due, 10)}})

	// The kitchen runs out while a shopper has a meal in the cart: no order
	// comes in for it, online or at the counter, and the colas still sell.
	if rec := shopper.do(http.MethodPost, store+"/cart", fill); rec.Code != http.StatusOK {
		t.Fatalf("cart: %d", rec.Code)
	}
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page(store + "/cart/checkout"))
	post("sold out", "/products/"+id(meal)+"/sold-out", url.Values{"soldOut": {"1"}}, "/products/")
	before := number(`SELECT count(*) FROM orders WHERE workspace_id = $1`)
	if quote == nil {
		t.Fatal("no quote before the meal sold out")
	}
	late := url.Values{"quote": {html.UnescapeString(quote[1])}, "name": {"Late"}, "email": {"late@example.test"}, "phone": {"555-0101"}}
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+store+"/cart/checkout", strings.NewReader(late.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://app.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	refused := httptest.NewRecorder()
	app.ServeHTTP(refused, req)
	if refused.Code == http.StatusCreated || !strings.Contains(strings.ToLower(refused.Body.String()), "sold out") {
		t.Errorf("a checkout opened before the meal sold out: %d", refused.Code)
	}
	soldOut := basket(map[int]int{meal: 1})
	soldOut.Set("token", "sold-out-token-000001")
	soldOut.Set("payMethod", "cash")
	soldOut.Set("payAmount", "11.00")
	rec := owner.do(http.MethodPost, "/addorder", soldOut)
	if rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "marked sold out") {
		t.Errorf("the counter sold a sold-out meal: %d", rec.Code)
	}
	if n := number(`SELECT count(*) FROM orders WHERE workspace_id = $1`); n != before {
		t.Errorf("%d orders came in for a sold-out meal", n-before)
	}
	sell(map[int]int{cola: 1}, "cash", "2.20", "")

	// Food is bought. Only the amount has to be typed.
	form := owner.page("/ledger?add=food")
	for _, want := range []string{"Food bought", "Total paid", `name="category" value="Food and ingredients"`, `name="kind" value="expense"`} {
		if !strings.Contains(form, want) {
			t.Errorf("the food form is missing %q", want)
		}
	}
	date := regexp.MustCompile(`name="date" value="([^"]+)"`).FindStringSubmatch(form)
	key := regexp.MustCompile(`name="requestKey" value="([^"]+)"`).FindStringSubmatch(form)
	food := url.Values{"food": {"1"}, "kind": {"expense"}, "category": {domain.FoodCategory}, "requestKey": {key[1]}, "date": {date[1]}, "amount": {"85.40"}, "description": {"Restaurant depot"}}
	for range 2 { // a double tap records it once
		post("food bought", "/ledger", food, "/ledger")
	}

	// Stock: 20 colas, less 3, plus 1, less 2 online, less 1. No meals.
	if n := number(`SELECT stock_quantity FROM products WHERE workspace_id = $1 AND id = $2`, cola); n != 15 {
		t.Errorf("%d colas left, want 15", n)
	}
	if n := number(`SELECT count(*) FROM stock_movements m JOIN products p ON p.id = m.product_id WHERE p.workspace_id = $1 AND p.id = $2`, meal); n != 0 {
		t.Errorf("%d stock movements for a dish", n)
	}
	// Books: five colas sold for good, at $1. Nothing for meals or for food
	// bought, which needs an accountant's rule first.
	balance := func(code string) int64 {
		t.Helper()
		return number(`SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l
			JOIN accounting_accounts a ON a.id = l.account_id JOIN accounting_journals j ON j.id = l.journal_id AND j.posted WHERE a.workspace_id = $1 AND a.code = $2`, code)
	}
	for code, want := range map[string]int64{"5100": 500, "1160": -500, "5190": 0, "5110": 0} {
		if got := balance(code); got != want {
			t.Errorf("account %s is %d, want %d", code, got, want)
		}
	}
	if n := number(`SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id AND j.posted WHERE j.workspace_id = $1`); n != 0 {
		t.Errorf("the books are out of balance by %d", n)
	}
	// Net sales: $23.40 less the refunded $10.80, then $14 online and $2.
	sold := number(`SELECT ((SELECT SUM(total - tax) FROM orders WHERE workspace_id = $1 AND status = 'fulfilled') * 100)::bigint
		- (SELECT SUM(net_cents) FROM sale_reversals r JOIN orders o ON o.id = r.order_id WHERE o.workspace_id = $1)::bigint`)
	if sold != 2860 || balance("4090") != -sold {
		t.Errorf("net sales %d, revenue in the books %d, want 2860", sold, -balance("4090"))
	}
	// Taxed at 10%, and the cash in the drawer is what was taken.
	if got := balance("2130"); got != -286 {
		t.Errorf("sales tax owed %d, want 286", -got)
	}
	// Summary: three meals' food was used ($9, one of them refunded) and
	// five colas. The estimate and what was paid stand side by side.
	summary := owner.page("/executive")
	for _, want := range []string{"$28.60", "$14.60", "food cost you estimated", "Estimated food cost of dishes sold", "$9.00", "Food you recorded buying", "$85.40", "not accounting results"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the business summary doesn't say %q", want)
		}
	}
	if n := number(`SELECT count(*) FROM ledger_entries WHERE workspace_id = $1`); n != 1 {
		t.Errorf("%d Ledger entries for one purchase", n)
	}

	if dir := os.Getenv("DAY_PAGES"); dir != "" { // to look at them in a browser
		os.WriteFile(dir+"/food.html", []byte(owner.page("/ledger?add=food")), 0o644)
		os.WriteFile(dir+"/summary.html", []byte(summary), 0o644)
	}

	// A shop with no dishes sees none of this.
	shopAcct := newAccount(t, ctx, pool, "retail@example.test")
	shopToken := strings.Repeat("t", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, shopAcct.User.ID, scheduleTokenHash(shopToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	shop := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: shopToken}}
	if strings.Contains(shop.page("/ledger"), "Food bought") || strings.Contains(shop.page("/executive"), "Food you recorded") {
		t.Error("a shop with no dishes is offered food records")
	}
}
