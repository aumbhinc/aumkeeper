package main

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"image"
	"image/png"
	"mime/multipart"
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
	"aumkeeper/internal/aispend"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The whole of the founder's acceptance journey for Swan Lake Food Mart, a gas
// station with a kitchen (#1103, #1540), through the real pages: photograph
// the menu, check it, put it on sale, publish it, take a counter order and an
// online one, cook, take payment, print the receipt and look at the profit.
//
// Only the model's answer is scripted, so this says nothing about how well or
// how fast a real menu is read, nor how long a person takes. It logs what the
// software itself takes for each step.
func TestSwanLakeJourney(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "m", "type": "message", "role": "assistant", "model": "claude-test", "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 2000, "output_tokens": 300},
			"content": []any{map[string]string{"type": "text", "text": `{"currency":"$","items":[
				{"name":"Chicken Meal","category":"Chicken","price":"","description":"","variants":[{"name":"2 pc","price":"7.99"},{"name":"3 pc","price":"9.99"}]},
				{"name":"Fries","category":"Sides","price":"2.49","description":"","variants":[]},
				{"name":"Family Bucket","category":"Chicken","price":"","description":"","variants":[]}]}`}}})
	}))
	defer provider.Close()
	for k, v := range map[string]string{"ANTHROPIC_API_KEY": "test-not-used", "ANTHROPIC_BASE_URL": provider.URL, "BASE_URL": "https://app.test",
		"STOREFRONT_BASE_DOMAIN": "", "STOREFRONT_ORDERS_ENABLED": "true", "CHECKOUT_SIGNING_KEY": strings.Repeat("k", 32)} {
		t.Setenv(k, v)
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_swan_lake")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	spend, err := aispend.ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	was := aiSpend
	aiSpend = &aispend.Guard{Pool: pool, Config: spend, Tier: func(context.Context, domain.Workspace) (domain.Tier, error) { return domain.TierIntelligent, nil }}
	t.Cleanup(func() { aiSpend = was })
	acct := newAccount(t, ctx, pool, "owner@swanlake.example.test")
	ws := acct.Workspace.ID
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &sentMail{}), true)
	token := strings.Repeat("w", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	owner := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}

	began, last := time.Now(), time.Now()
	step := func(name string) {
		t.Logf("%-28s %6.2f s", name, time.Since(last).Seconds())
		last = time.Now()
	}
	number := func(q string, args ...any) (n int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, append([]any{ws}, args...)...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	post := func(what, path string, form url.Values, want string) string {
		t.Helper()
		rec := owner.do(http.MethodPost, path, form)
		at := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(at, want) {
			t.Fatalf("%s: status %d to %q\n%.1200s", what, rec.Code, at, rec.Body.String())
		}
		return at
	}
	says := func(what, page string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(html.UnescapeString(page), want) {
				t.Errorf("%s: the page doesn't say %q", what, want)
			}
		}
	}

	// 1. Photograph the menu.
	var photo, body bytes.Buffer
	if err := png.Encode(&photo, image.NewGray(image.Rect(0, 0, 40, 40))); err != nil {
		t.Fatal(err)
	}
	m := multipart.NewWriter(&body)
	f, _ := m.CreateFormFile("file", "menu.png")
	f.Write(photo.Bytes())
	m.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test/products/import/menu", &body)
	req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: token})
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	menu := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the photo: %d %.600s", rec.Code, rec.Body.String())
	}
	check := owner.page(menu)
	for n := 0; n < 100 && strings.Contains(check, "Aum is reading"); n++ {
		time.Sleep(50 * time.Millisecond)
		check = owner.page(menu)
	}
	step("photograph and read")

	// 2. The owner checks it: nothing is on sale before that. One size's price
	// is corrected, and the bucket, whose price wasn't printed, stays a draft.
	says("the check", check, "4 products to add", "1 has no price", "2 pc", "3 pc", "Nothing has been added yet")
	if n := number(`SELECT count(*) FROM products WHERE workspace_id = $1`); n != 0 {
		t.Fatalf("%d products before the owner approved", n)
	}
	approve := url.Values{"revision": {"1"}, "then": {"add"}, "confirmed": {"1"}}
	for n, x := range [][2]string{{"Chicken Meal", "8.49"}, {"Chicken Meal", "9.99"}, {"Fries", "2.49"}, {"Family Bucket", ""}} {
		i := strconv.Itoa(n)
		approve.Add("line", i)
		approve.Set("keep"+i, "1")
		approve.Set("name"+i, x[0])
		approve.Set("price"+i, x[1])
	}
	post("approve", menu+"/menu", approve, menu)
	if worked, err := newProductImports(pool).Work(ctx); err != nil || !worked {
		t.Fatalf("add: %v %v", worked, err)
	}
	says("added", owner.page(menu), "4 products added", "3 for sale, 1 not yet", "Start a sale")
	step("approve and add")

	// The store also sells drinks from its shelf, and the owner knows roughly
	// what a meal costs to make.
	post("cola", "/addproduct", url.Values{"name": {"Cola"}, "price": {"2.00"}, "cost": {"1.00"}, "stockQuantity": {"24"}, "status": {"active"}}, "/")
	id := func(name, variant string) int {
		t.Helper()
		return int(number(`SELECT id FROM products WHERE workspace_id = $1 AND name = $2 AND variant = $3`, name, variant))
	}
	meal, fries, cola := id("Chicken Meal", "2 pc"), id("Fries", ""), id("Cola", "")
	estimates := url.Values{}
	for product, cost := range map[int]string{meal: "3.00", fries: "0.75"} {
		p := strconv.Itoa(product)
		estimates.Add("dish", p)
		estimates.Set("was"+p, "0")
		estimates.Set("cost"+p, cost)
	}
	post("estimates", handlers.FoodCostsPath+"/estimates", estimates, handlers.FoodCostsPath)
	step("drinks and estimates")

	// 3. Publish: two picked, then the rest at once. The draft stays off.
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "swan-lake", DisplayName: "Swan Lake Food Mart", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	const list, store = "/online-store/products", "/shop/swan-lake"
	if strings.Contains(shopper.page(store), "Chicken Meal") {
		t.Error("the menu is online before the owner published it")
	}
	post("publish two", list, url.Values{"action": {"picked"}, "pick": {strconv.Itoa(meal), strconv.Itoa(fries)}}, list+"?added=2")
	post("publish the rest", list, url.Values{"action": {"all"}}, list+"?added=2") // the 3 pc and the cola
	front := shopper.page(store)
	says("the store", front, "Chicken Meal", "Fries", "$8.49")
	if strings.Contains(front, "Family Bucket") {
		t.Error("a product without a price is online")
	}
	step("publish")

	// 4. A counter sale, food and a drink in one basket, with its receipt.
	post("tax", "/addorder/tax", url.Values{"rate": {"10"}}, "/")
	sale := url.Values{"customer": {"walkin"}, "action": {"charge"}, "token": {"swan-lake-counter-0001"}, "payMethod": {"cash"}, "payAmount": {"14.28"}}
	for _, product := range []int{meal, fries, cola} { // 8.49 + 2.49 + 2.00 = 12.98, and 1.30 tax
		sale.Add("product", strconv.Itoa(product))
		sale.Add("quantity", "1")
		sale.Add("discount", "")
		sale.Add("pack", "")
	}
	receipt := post("counter sale", "/addorder", sale, "/orders/")
	says("the receipt", owner.page(receipt), "Chicken Meal", "Fries", "Cola", "$12.98", "$1.30", "$14.28")
	step("counter sale and receipt")
	t.Logf("%-28s %6.2f s", "photograph to first receipt", time.Since(began).Seconds())

	// 5. An online order: ordered, accepted, cooked, handed over and paid.
	if rec := shopper.do(http.MethodPost, store+"/cart", url.Values{"qty_" + strconv.Itoa(meal): {"2"}, "qty_" + strconv.Itoa(cola): {"1"}}); rec.Code != http.StatusOK {
		t.Fatalf("cart: %d", rec.Code)
	}
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page(store + "/cart/checkout"))
	if quote == nil {
		t.Fatal("checkout has no quote")
	}
	order := httptest.NewRequest(http.MethodPost, "https://app.test"+store+"/cart/checkout", strings.NewReader(url.Values{"quote": {html.UnescapeString(quote[1])}, "name": {"Guest"}, "email": {"guest@example.test"}, "phone": {"555-0100"}}.Encode()))
	order.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	order.Header.Set("Origin", "https://app.test")
	placed := httptest.NewRecorder()
	app.ServeHTTP(placed, order)
	if placed.Code != http.StatusCreated {
		t.Fatalf("online order: %d %.600s", placed.Code, placed.Body.String())
	}
	online := number(`SELECT max(id) FROM orders WHERE workspace_id = $1`)
	says("the kitchen's list", owner.page(handlers.PickupQueuePath), "2 × Chicken Meal (2 pc)", "1 × Cola", "Guest")
	at := handlers.PickupQueuePath + "/" + strconv.FormatInt(online, 10)
	due := number(`SELECT (total * 100)::bigint FROM orders WHERE workspace_id = $1 AND id = $2`, online)
	for n, form := range []url.Values{{"action": {"accept"}, "estimate": {"15"}}, {"action": {"prepare"}}, {"action": {"ready"}},
		{"action": {"paid"}, "method": {"card"}, "due": {strconv.FormatInt(due, 10)}}} {
		form.Set("version", strconv.FormatInt(number(`SELECT COALESCE((SELECT version FROM pickup_workflows w JOIN orders o ON o.id = w.order_id WHERE o.workspace_id = $1 AND o.id = $2), 0)`, online), 10))
		form.Set("event", "swan-lake-event-"+strconv.Itoa(n))
		if to := post("kitchen "+form.Get("action"), at, form, handlers.PickupQueuePath); strings.Contains(to, "notice=changed") {
			t.Fatalf("%s was refused", form.Get("action"))
		}
	}
	says("the online receipt", owner.page("/orders/"+strconv.FormatInt(online, 10)+"/receipt"), "Chicken Meal", "Cola", "$18.98")
	step("online order to paid")

	// 6. Profit: $31.96 sold. Three meals and fries cost about $9.75 by the
	// owner's estimate, and two colas cost $2.00.
	says("the summary", owner.page("/executive"), "$31.96", "$20.21", "food cost you estimated", "$9.75", "Your books are incomplete")
	// Meals 25.47 and fries 2.49 are the dishes.
	says("food costs", owner.page(handlers.FoodCostsPath), "$27.96 of dishes sold", "$18.21", "haven't chosen")
	if n := number(`SELECT stock_quantity FROM products WHERE workspace_id = $1 AND id = $2`, cola); n != 22 {
		t.Errorf("%d colas left, want 22", n)
	}
	if n := number(`SELECT count(*) FROM stock_movements m JOIN products p ON p.id = m.product_id WHERE p.workspace_id = $1 AND NOT p.track_stock`); n != 0 {
		t.Errorf("%d stock movements for dishes", n)
	}
	if n := number(`SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id AND j.posted WHERE j.workspace_id = $1`); n != 0 {
		t.Errorf("the books are out of balance by %d", n)
	}
	step("review profit")
	if took := time.Since(began); took > 60*time.Second {
		t.Errorf("the software alone took %s", took)
	}
}
