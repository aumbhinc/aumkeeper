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
	for _, want := range []string{"$28.60", "$14.60", "food cost you estimated", "Estimated food cost of dishes sold", "$9.00", "Food you recorded buying", "$85.40", "not accounting results", "Your books are incomplete"} {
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

	// The owner chooses how food reaches the books (#1540).
	const page = handlers.FoodCostsPath
	says := func(what, body string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(html.UnescapeString(body), want) {
				t.Errorf("%s: the page doesn't say %q", what, want)
			}
		}
	}
	// $19 of meals: $9 after the discount and the refund, $10 online.
	says("before a choice", owner.page(page), "$19.00 of dishes sold", "$9.00 you estimate", "$10.00", "$85.40", "haven't chosen", "Your books are incomplete", "Not available yet")
	yes := url.Values{"method": {domain.FoodWhenBought}, "cost": {"5110"}, "pay": {"1110"}, "accountant": {"R. Lama, CPA"}, "approved": {"1"}}
	for _, left := range []string{"cost", "pay", "accountant", "approved"} {
		form := url.Values{}
		for k, v := range yes {
			if k != left {
				form[k] = v
			}
		}
		if rec := owner.do(http.MethodPost, page+"/method", form); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("a choice without %s: %d", left, rec.Code)
		}
	}
	if rec := owner.do(http.MethodPost, page+"/method", url.Values{"method": {"ingredients"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a method that isn't available: %d", rec.Code)
	}
	role := func(to string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = $2 WHERE workspace_id = $1`, ws, to); err != nil {
			t.Fatal(err)
		}
	}
	role("admin")
	if rec := owner.do(http.MethodPost, page+"/method", yes); rec.Code != http.StatusForbidden {
		t.Errorf("an admin chose the accounting: %d", rec.Code)
	}
	role("member")
	if rec := owner.do(http.MethodGet, page, nil); rec.Code != http.StatusForbidden {
		t.Errorf("a member sees food costs: %d", rec.Code)
	}
	role("owner")
	if n := number(`SELECT count(*) FROM food_cost_methods WHERE workspace_id = $1`); n != 0 {
		t.Fatalf("%d refused choices were saved", n)
	}
	for range 2 {
		post("choose", page+"/method", yes, page)
	}
	if n := number(`SELECT count(*) FROM food_cost_methods WHERE workspace_id = $1`); n != 1 {
		t.Errorf("a double tap saved %d choices", n)
	}
	// What was recorded before stays out of the books, and the page says so.
	if got := balance("5110"); got != 0 {
		t.Errorf("choosing posted %d", got)
	}
	says("after choosing", owner.page(page), "R. Lama, CPA", "1 food purchase ($85.40) isn't in them, because you hadn't chosen")

	buy := func(key, amount, from string, want int) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"food": {"1"}, "kind": {"expense"}, "category": {domain.FoodCategory}, "requestKey": {key}, "date": {date[1]}, "amount": {amount}, "paidFrom": {from}}
		rec := owner.do(http.MethodPost, "/ledger", form)
		if rec.Code != want {
			t.Fatalf("food for %s from %s: %d, want %d", amount, from, rec.Code, want)
		}
		return rec
	}
	says("the food form", owner.page("/ledger?add=food"), "Paid from", "Register drawer", "or later goes into your books")
	keyFor := func(n int) string { return strings.Repeat("k", len(key[1])-1) + strconv.Itoa(n) }
	for range 2 { // a double tap posts it once
		buy(keyFor(1), "40.10", "", http.StatusSeeOther)
	}
	if to := buy(keyFor(1), "40.10", "", http.StatusSeeOther).Header().Get("Location"); !strings.Contains(to, "done=food-in-books") {
		t.Errorf("a posted purchase says %q", to)
	}
	buy(keyFor(2), "12.05", "2110", http.StatusSeeOther)
	buy(keyFor(2), "12.05", "1110", http.StatusConflict) // the same form, another account
	buy(keyFor(3), "5.00", "1131", http.StatusSeeOther)
	buy(keyFor(4), "5.00", "4090", http.StatusUnprocessableEntity)
	check := func(when string, want map[string]int64) {
		t.Helper()
		for code, cents := range want {
			if got := balance(code); got != cents {
				t.Errorf("%s: account %s is %d, want %d", when, code, got, cents)
			}
		}
		if n := number(`SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id AND j.posted WHERE j.workspace_id = $1`); n != 0 {
			t.Errorf("%s: the books are out of balance by %d", when, n)
		}
	}
	// Cost once, from three places; merchandise cost, stock and sales as before.
	check("bought", map[string]int64{"5110": 5715, "1110": -4010, "2110": -1205, "1131": -500, "5100": 500, "1160": -500, "4090": -2860})
	// The estimate is still only an estimate.
	says("bought", owner.page(page), "$57.15", "$142.55", "$10.00")
	says("the summary", owner.page("/executive"), "Food cost in your books", "$57.15", "$14.60")

	// Deleting one reverses it, once.
	entry := number(`SELECT id FROM ledger_entries WHERE workspace_id = $1 AND amount = 12.05`)
	post("delete", "/ledger/"+strconv.FormatInt(entry, 10)+"/delete", url.Values{}, "/ledger")
	if rec := owner.do(http.MethodPost, "/ledger/"+strconv.FormatInt(entry, 10)+"/delete", url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("deleted twice: %d", rec.Code)
	}
	check("deleted", map[string]int64{"5110": 4510, "2110": 0, "1110": -4010})

	// Closed books refuse both, and nothing is half saved.
	post("close", "/ledger/close-books", url.Values{"through": {date[1]}}, "/ledger")
	entries := number(`SELECT count(*) FROM ledger_entries WHERE workspace_id = $1`)
	says("closed", buy(keyFor(5), "9.99", "1110", http.StatusUnprocessableEntity).Body.String(), "closed")
	entry = number(`SELECT id FROM ledger_entries WHERE workspace_id = $1 AND amount = 40.10`)
	if rec := owner.do(http.MethodPost, "/ledger/"+strconv.FormatInt(entry, 10)+"/delete", url.Values{}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("deleted from closed books: %d", rec.Code)
	}
	if n := number(`SELECT count(*) FROM ledger_entries WHERE workspace_id = $1`); n != entries {
		t.Errorf("closed books: %d entries, had %d", n, entries)
	}
	check("closed", map[string]int64{"5110": 4510, "1110": -4010})
	if _, err := pool.Exec(ctx, `DELETE FROM accounting_period_locks WHERE workspace_id = $1`, ws); err != nil {
		t.Logf("reopen by hand: %v", err)
	}

	// Another choice leaves what is posted alone.
	post("choose again", page+"/method", url.Values{"method": {domain.FoodOutside}}, page)
	says("outside", owner.page(page), "outside AumKeeper", "Your books here are incomplete", "R. Lama, CPA", "$45.10 of food cost is already in your books")
	check("outside", map[string]int64{"5110": 4510})
	if to := buy(keyFor(6), "7.77", "", http.StatusSeeOther).Header().Get("Location"); !strings.Contains(to, "done=food-not-in-books") {
		t.Errorf("a purchase left to the accountant says %q", to)
	}
	check("left to the accountant", map[string]int64{"5110": 4510})
	says("left to the accountant", owner.page(page), "1 food purchase ($7.77) isn't in them, because your accountant records that food outside", "Don't add it here too")
	// Back to posting: the accountant already has that one, so nobody is
	// asked to add it.
	post("post again", page+"/method", yes, page)
	says("posting again", owner.page(page), "($7.77) isn't in them, because your accountant records that food outside", "Don't add it here too", "($85.40)")

	// Estimates, for every dish on one page.
	shown := strconv.FormatInt(int64(meal), 10)
	estimate := func(was, now string) url.Values {
		return url.Values{"dish": {shown}, "was" + shown: {was}, "cost" + shown: {now}}
	}
	for form, want := range map[string]int{"two": http.StatusUnprocessableEntity, "1.234": http.StatusUnprocessableEntity, "-1": http.StatusUnprocessableEntity} {
		if rec := owner.do(http.MethodPost, page+"/estimates", estimate("300", form)); rec.Code != want {
			t.Errorf("an estimate of %q: %d", form, rec.Code)
		}
	}
	for range 2 {
		post("estimate", page+"/estimates", estimate("300", "$3.25"), page)
	}
	if rec := owner.do(http.MethodPost, page+"/estimates", estimate("300", "4")); rec.Code != http.StatusConflict {
		t.Errorf("an old page overwrote an estimate: %d", rec.Code)
	}
	stocked := strconv.Itoa(cola)
	if rec := owner.do(http.MethodPost, page+"/estimates", url.Values{"dish": {stocked}, "was" + stocked: {"100"}, "cost" + stocked: {"5"}}); rec.Code != http.StatusConflict {
		t.Errorf("a stocked product's cost was changed as an estimate: %d", rec.Code)
	}
	if n := number(`SELECT (cost * 100)::bigint FROM products WHERE workspace_id = $1 AND id = $2`, meal); n != 325 {
		t.Errorf("the estimate is %d", n)
	}
	if dir := os.Getenv("DAY_PAGES"); dir != "" {
		os.WriteFile(dir+"/foodcosts.html", []byte(owner.page(page)), 0o644)
		os.WriteFile(dir+"/summary2.html", []byte(owner.page("/executive")), 0o644)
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
	// Nor can another business read or change the kitchen's.
	if other := shop.page(page); strings.Contains(other, "Chicken meal") || strings.Contains(other, "R. Lama") {
		t.Error("another business sees the kitchen's food costs")
	}
	if rec := shop.do(http.MethodPost, page+"/estimates", estimate("325", "9")); rec.Code != http.StatusConflict {
		t.Errorf("another business changed an estimate: %d", rec.Code)
	}
}
