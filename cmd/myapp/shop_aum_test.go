package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seedSoda gives the Corner Shop the soda shelf of the gas station #1746 was
// reported from: names as its import wrote them, and only one product anyone
// has counted. A second business sells its own coke.
func seedSoda(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (ids map[string]int) {
	t.Helper()
	seedScreenshotData(t, ctx, pool)
	ids = map[string]int{}
	for i, name := range []string{"Coke Classic 20 Oz", "Coke Classic 12 Oz", "Coke Cherry 20 Oz", "Coke Diet 20 Oz", "Cherry Coke Zero 20", "Coke 12 Pack"} {
		stock := 0
		if i == 0 {
			stock = 7
		}
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, status, online_published, online_pickup, online_price, category)
			SELECT workspace_id, 'SODA-' || $1::text, $2, 2.99, 1.37, $3, 'active', TRUE, TRUE, 2.99, 'Soda' FROM products WHERE name = 'Cold brew coffee' RETURNING id`,
			fmt.Sprint(i), name, stock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	var other int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ('Other Store') RETURNING id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	var id int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'X-1', 'Secret Rival Coke 2 Liter', 1, 50, 'active', TRUE, TRUE, 1) RETURNING id`, other).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ids["rival"] = id
	return ids
}

type aumAnswer struct {
	Kind, Message string
	Products      []struct {
		Name, Price, Note, Href string
		Do                      *struct {
			Verb              string
			Product, Quantity int
		}
	}
	Links []struct{ Label, Href string }
	Cart  *struct {
		Count   int
		Total   string
		Changed bool
	}
	Talk json.RawMessage
}

// TestShopAum takes a customer from the founder's own words (#1746) to a
// placed pickup order, through the real router and database.
func TestShopAum(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "shop_aum")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ids := seedSoda(t, ctx, pool)
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	const shop = "/shop/corner-shop"
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	talk := json.RawMessage(`{}`)
	addr := 0
	send := func(body string, header ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://app.test"+shop+"/aum", strings.NewReader(body))
		// Its own address each time: the allowance has its own check below.
		addr++
		req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", addr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://app.test")
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		for n, v := range shopper.cookies {
			req.AddCookie(&http.Cookie{Name: n, Value: v})
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	keep := func(rec *httptest.ResponseRecorder) {
		for _, c := range rec.Result().Cookies() {
			if c.Name == "aum_cart" && c.Path == shop {
				if c.MaxAge < 0 {
					delete(shopper.cookies, c.Name)
				} else {
					shopper.cookies[c.Name] = c.Value
				}
			}
		}
	}
	read := func(rec *httptest.ResponseRecorder) aumAnswer {
		t.Helper()
		var a aumAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("status %d: %v\n%s", rec.Code, err, rec.Body)
		}
		// Never a cost, a stock count or another store's product.
		for _, private := range []string{"1.37", `"stock`, "SODA-", "Rival"} {
			if strings.Contains(rec.Body.String(), private) {
				t.Errorf("the answer holds %q: %s", private, rec.Body)
			}
		}
		talk = a.Talk
		keep(rec)
		return a
	}
	say := func(text string) aumAnswer {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"text": text, "talk": talk})
		return read(send(string(b)))
	}
	expect := func(text string, count int, total string, says ...string) aumAnswer {
		t.Helper()
		a := say(text)
		for _, s := range says {
			if !strings.Contains(a.Message, s) {
				t.Errorf("%q: answer lacks %q: %s", text, s, a.Message)
			}
		}
		if a.Cart == nil || a.Cart.Count != count || a.Cart.Total != total {
			t.Errorf("%q: cart %+v, want %d and %s (%s)", text, a.Cart, count, total, a.Message)
		}
		return a
	}
	orders := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := orders()

	// The founder's words.
	start := time.Now()
	expect("Order Coke Classic 20oz.", 1, "$2.99", "Added 1 Coke Classic 20 Oz", "$2.99")
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("an ordinary command took %v", took)
	}
	if page := shopper.page(shop + "/cart"); !strings.Contains(page, "Coke Classic 20 Oz") || !strings.Contains(page, `value="1"`) {
		t.Error("the cart page should hold the coke")
	}

	// The conversation goes on.
	expect("make it 3", 3, "$8.97", "now has 3 Coke Classic 20 Oz")
	expect("one more", 4, "$11.96")
	expect("remove 2 cokes", 2, "$5.98")
	a := expect("order cherry coke 20 oz", 2, "$5.98", "hasn't made it available to order online yet", "instead")
	if len(a.Products) != 2 || a.Products[0].Do != nil || a.Products[1].Do == nil || a.Products[1].Do.Product != ids["Coke Classic 20 Oz"] {
		t.Errorf("cherry coke: %+v, want it without a button and the one that can be ordered with one", a.Products)
	}
	expect("yes", 3, "$8.97")
	expect("add 50 coke classic 20oz", 3, "$8.97", "doesn't have that many")
	expect("add 500 coke classic 20oz", 3, "$8.97", "up to 100")
	expect("don't add coke", 3, "$8.97", "haven't changed your cart")
	expect("add 0 coke classic 20oz", 3, "$8.97", "How many")
	expect("add 9223372036854775807 coke classic 20oz", 3, "$8.97", "up to 100")
	expect("order unicorn steaks", 3, "$8.97", "couldn't find")
	expect("order a pack of marlboro", 3, "$8.97", "can't be ordered here")
	expect("add rival coke 2 liter", 3, "$8.97", "couldn't find")
	expect("add an everything bagel and honey", 4, "$11.72", "Added 1 Everything bagel", "Is this what you mean by “honey”?")
	expect("yes", 5, "$22.72", "Added 1 Local honey 12 oz")
	expect("what's in my cart?", 5, "$22.72", "3 × Coke Classic 20 Oz, $8.97")
	expect("empty my cart and add 2 coke classic 20oz", 2, "$5.98", "emptied your cart", "Added 2 Coke Classic 20 Oz")
	expect("add an everything bagel then remove it", 2, "$5.98", "Added 1 Everything bagel", "took Everything bagel out")
	expect("remove 0 coke", 2, "$5.98", "Nothing was changed")
	expect("empty my cart", 0, "$0.00")
	if shopper.cookies["aum_cart"] != "" {
		t.Error("an emptied cart keeps its cookie")
	}

	// Another store's product, by its ID.
	for _, body := range []string{
		fmt.Sprintf(`{"do":{"verb":"add","product":%d,"quantity":1}}`, ids["rival"]),
		fmt.Sprintf(`{"text":"yes","talk":{"shown":[%d],"verb":"add","quantity":1}}`, ids["rival"]),
		fmt.Sprintf(`{"do":{"verb":"add","product":%d,"quantity":-4}}`, ids["Coke Classic 20 Oz"]),
		fmt.Sprintf(`{"do":{"verb":"add","product":%d,"quantity":1}}`, ids["Coke Classic 12 Oz"]),
	} {
		if a := read(send(body)); a.Cart.Changed || a.Cart.Count != 0 {
			t.Errorf("%s changed the cart: %+v", body, a)
		}
	}
	// Refused requests change nothing.
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"another site": send(`{"text":"order coke"}`, "Origin", "https://evil.test"),
		"a form":       send(`text=order+coke`, "Content-Type", "application/x-www-form-urlencoded"),
		"not JSON":     send(`order coke`),
		"too long":     send(`{"text":"` + strings.Repeat("a", 501) + `"}`),
	} {
		if rec.Code < 400 || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: status %d, cookies %v", name, rec.Code, rec.Result().Cookies())
		}
	}

	// A lost answer: asking again from the same cart adds once.
	one := send(`{"text":"order coke classic 20oz"}`)
	if a := read(send(`{"text":"order coke classic 20oz"}`)); one.Code != http.StatusOK || a.Cart.Count != 1 {
		t.Errorf("the same request twice: %+v", a)
	}

	// "Place my order" leads to checkout; only the customer's own
	// confirmation there places it, once.
	a = expect("place my order", 1, "$2.99", "until you confirm")
	if len(a.Links) == 0 || a.Links[0].Href != shop+"/cart/checkout" || orders() != before {
		t.Fatalf("place my order: links %+v, %d new orders", a.Links, orders()-before)
	}
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page(shop + "/cart/checkout"))
	if quote == nil {
		t.Fatal("checkout has no quote to confirm")
	}
	rec := shopper.do(http.MethodPost, shop+"/cart/checkout", url.Values{"quote": {html.UnescapeString(quote[1])}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}})
	if rec.Code >= 400 || orders() != before+1 {
		t.Fatalf("confirming: status %d, %d new orders", rec.Code, orders()-before)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, ids["Coke Classic 20 Oz"]).Scan(&left); err != nil || left != 6 {
		t.Errorf("stock after the order: %d, %v; want 6", left, err)
	}

	// An adults-only store asks for age first; a hidden one answers 404.
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET age_gate = 21 WHERE slug = 'corner-shop'`); err != nil {
		t.Fatal(err)
	}
	if a := read(send(`{"text":"order coke classic 20oz"}`)); !strings.Contains(a.Message, "confirm their age") || len(a.Products) != 0 {
		t.Errorf("before the age check: %+v", a)
	}
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET enabled = FALSE, age_gate = NULL WHERE slug = 'corner-shop'`); err != nil {
		t.Fatal(err)
	}
	if rec := send(`{"text":"order coke classic 20oz"}`); rec.Code != http.StatusNotFound {
		t.Errorf("a hidden store: status %d", rec.Code)
	}
	// The allowance: one visitor can't hammer the catalog.
	limited := false
	for range 40 {
		addr = 200
		limited = limited || send(`{"text":"order coke"}`).Code == http.StatusTooManyRequests
	}
	if !limited {
		t.Error("40 requests in a row from one address were all answered")
	}
}

// TestShopAumInBrowser types the founder's words into the real store page on
// a phone and finds the coke in the cart.
func TestShopAumInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_shop_aum")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seedSoda(t, ctx, pool)
	templates := loadTemplates(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 90*time.Second)
	defer cancelT()
	const aum = `document.querySelector("aum-guide").shadowRoot`
	wait := func(what, js string) {
		t.Helper()
		var ok bool
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if err := chromedp.Run(bctx, chromedp.Evaluate(`!!(`+js+`)`, &ok)); err == nil && ok {
				return
			}
		}
		var page string
		_ = chromedp.Run(bctx, chromedp.Evaluate(`location.href + " " + (document.querySelector("aum-guide") ? `+aum+`.getElementById("log").textContent : document.body.textContent)`, &page))
		t.Fatalf("%s: never happened (%s)", what, page)
	}
	if err := chromedp.Run(bctx, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile), chromedp.Navigate(base+"/shop/corner-shop")); err != nil {
		t.Fatal(err)
	}
	wait("Aum on the page", `document.querySelector("aum-guide") && `+aum+`.getElementById("open")`)
	if err := chromedp.Run(bctx, chromedp.Evaluate(aum+`.getElementById("open").click()`, nil),
		chromedp.KeyEvent("Order Coke Classic 20oz."), chromedp.KeyEvent(kb.Enter)); err != nil {
		t.Fatal(err)
	}
	wait("the coke added", aum+`.getElementById("log").textContent.includes("Added 1 Coke Classic 20 Oz")`)
	wait("the page's own cart link", `document.querySelector("a.commerce-cart-link").textContent.includes("1 item · $2.99")`)
	if err := chromedp.Run(bctx, chromedp.Navigate(base+"/shop/corner-shop/cart")); err != nil {
		t.Fatal(err)
	}
	wait("the coke in the cart", `document.querySelector("#cart h2") && document.querySelector("#cart h2").textContent === "Coke Classic 20 Oz" && document.querySelector(".commerce-total dd").textContent === "$2.99"`)
	// On a cart page that is itself the answer to a form, Aum's change must
	// survive closing Aum: sending the form again would add another.
	if err := chromedp.Run(bctx, chromedp.Navigate(base+"/shop/corner-shop?q=classic")); err != nil {
		t.Fatal(err)
	}
	wait("the coke's box", `document.querySelector("input[name^=qty_]")`)
	if err := chromedp.Run(bctx, chromedp.Evaluate(`(function(){var i=document.querySelector("input[name^=qty_]");i.value=1;i.dispatchEvent(new Event("change",{bubbles:true}));document.getElementById("add-to-cart").click()})()`, nil)); err != nil {
		t.Fatal(err)
	}
	wait("two in the posted cart", `location.pathname.endsWith("/cart") && document.querySelector("input[name^=qty_]").value === "2" && document.querySelector("aum-guide")`)
	if err := chromedp.Run(bctx, chromedp.Evaluate(aum+`.getElementById("open").click()`, nil),
		chromedp.KeyEvent("change coke to 5"), chromedp.KeyEvent(kb.Enter)); err != nil {
		t.Fatal(err)
	}
	wait("five", aum+`.getElementById("log").textContent.includes("now has 5 Coke Classic 20 Oz")`)
	if err := chromedp.Run(bctx, chromedp.Evaluate(`window.old = true; `+aum+`.getElementById("close").click()`, nil)); err != nil {
		t.Fatal(err)
	}
	wait("still five after closing Aum", `!window.old && document.querySelector("#cart input[name^=qty_]") && document.querySelector("#cart input[name^=qty_]").value === "5"`)
}
