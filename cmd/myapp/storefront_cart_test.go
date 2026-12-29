package main

import (
	"context"
	"encoding/base64"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestStorefrontCartAcceptance checks the rest of issue 522 through the real
// router: size or option, price and availability on each tile; adding an
// unavailable product is refused with a reason and leaves the saved cart
// alone; a saved line that changed is explained; lines can be removed; the
// cart is kept for 24 hours and belongs to one store; page two of a search
// is reachable; hidden products can be neither seen nor added.
func TestStorefrontCartAcceptance(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "storefront_cart")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seedScreenshotData(t, ctx, pool) // Corner Shop: coffee, bagel and honey published; oat milk not
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	store := "/shop/corner-shop"

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	id := func(name string) string {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE name = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(n)
	}
	coffee, bagel, honey, oat := id("Cold brew coffee"), id("Everything bagel"), id("Local honey 12 oz"), id("Oat milk 1 L")
	get := func(b *browser, path string) string {
		t.Helper()
		rec := b.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	// post sends a cart form. A refused request must not touch the cart.
	post := func(path string, want int, form url.Values) string {
		t.Helper()
		before := shopper.cookies["aum_cart"]
		rec := shopper.do(http.MethodPost, store+path, form)
		if rec.Code != want {
			t.Fatalf("POST %s %v: status %d, want %d", path, form, rec.Code, want)
		}
		if want != http.StatusOK && (shopper.cookies["aum_cart"] != before || len(rec.Result().Cookies()) != 0) {
			t.Fatalf("POST %s %v: a refused request changed the saved cart", path, form)
		}
		return rec.Body.String()
	}
	add := func(product, qty string) url.Values { return url.Values{"qty_" + product: {qty}} }

	// Size or option, price and availability on the tile.
	var family int
	if err := pool.QueryRow(ctx, `INSERT INTO product_families (workspace_id, name) SELECT workspace_id, 'Coffee' FROM products WHERE id = $1 RETURNING id`, coffee).Scan(&family); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE products SET family_id = $1, variant = 'Large' WHERE id = $2`, family, coffee)
	exec(`UPDATE products SET stock_quantity = 0 WHERE id = $1`, bagel)
	tiles := get(shopper, store)
	if !strings.Contains(tiles, "Option:</span> Large") || !strings.Contains(tiles, "$4.50") || !strings.Contains(tiles, ">Available</p>") ||
		!strings.Contains(tiles, ">Sold out</p>") {
		t.Error("tiles should show the option, the price and Available or Sold out")
	}
	if !strings.Contains(tiles, `name="qty_`+coffee+`"`) || strings.Contains(tiles, `name="qty_`+bagel+`"`) {
		t.Error("a sold out product must have no quantity box")
	}

	// Refusals say why and leave the cart alone (a failed request keeps it).
	post("/cart", http.StatusOK, add(coffee, "2"))
	saved := shopper.cookies["aum_cart"]
	if body := post("/cart", http.StatusConflict, add(bagel, "1")); !strings.Contains(body, "Sold out") || !strings.Contains(body, "Everything bagel is sold out") {
		t.Error("a sold out product needs a plain explanation")
	}
	exec(`UPDATE products SET stock_quantity = 3 WHERE id = $1`, bagel)
	if body := post("/cart", http.StatusConflict, add(bagel, "5")); !strings.Contains(body, "have that many Everything bagel") {
		t.Error("too many of a product needs a plain explanation")
	}
	if body := post("/cart", http.StatusConflict, add(oat, "1")); !strings.Contains(body, "sold online right now") || strings.Contains(body, "Oat milk") {
		t.Error("a hidden product can't be added, and its name stays private")
	}
	// Limits, for one form or added up, say what to do and link back (#1362).
	if body := post("/cart", http.StatusBadRequest, add(coffee, "101")); !strings.Contains(body, "Check the quantities") || !strings.Contains(body, `href="`+store+`"`) {
		t.Errorf("a quantity over the limit needs a page with a way back: %q", body)
	}
	if body := post("/cart", http.StatusBadRequest, add(coffee, "99")); !strings.Contains(body, "more than one cart can hold") || !strings.Contains(body, `href="`+store+`/cart"`) {
		t.Errorf("a cart over the limit needs a page with a way back: %q", body)
	}
	if shopper.cookies["aum_cart"] != saved || !strings.Contains(get(shopper, store+"/cart"), `name="qty_`+coffee+`" min="0" max="100" required value="2"`) {
		t.Fatal("refused requests must keep the saved cart")
	}

	// Pending quantities are not the saved cart: tiles start at 0.
	post("/cart", http.StatusOK, add(honey, "1"))
	if body := get(shopper, store); !strings.Contains(body, `name="qty_`+coffee+`" min="0" max="100" value="0"`) || !strings.Contains(body, "· 3 items · $20.00") {
		t.Error("the store page should keep saved items in the cart summary and start every pending quantity at 0")
	}
	cookieOf3 := shopper.cookies["aum_cart"]

	// Another store never sees this cart.
	other := newAccount(t, ctx, pool, "owner@other-shop.example")
	if err := repository.SaveStorefront(ctx, pool, other.Workspace.ID, repository.Storefront{WorkspaceID: other.Workspace.ID, Slug: "other-shop",
		DisplayName: "Other Shop", PickupAddress: "1 Side St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	visitor := &browser{t: t, app: app, cookies: map[string]string{"aum_cart": cookieOf3}}
	if !strings.Contains(get(visitor, "/shop/other-shop/cart"), "Your cart is empty") || strings.Contains(get(visitor, "/shop/other-shop"), " items · ") {
		t.Error("a cart from another store leaked")
	}

	// A saved line that changed is explained, once, and the cart is fixed.
	exec(`UPDATE products SET online_published = FALSE WHERE id = $1`, honey)
	exec(`UPDATE products SET online_price = 5 WHERE id = $1`, coffee)
	body := get(shopper, store+"/cart")
	for _, want := range []string{"Your cart changed", "no longer sells", "The price of Cold brew coffee (Large) changed from $4.50 to $5.00", "$10.00"} {
		if !strings.Contains(body, want) {
			t.Errorf("cart page after the changes lacks %q", want)
		}
	}
	if strings.Contains(body, "Local honey") || strings.Contains(get(shopper, store+"/cart"), "Your cart changed") {
		t.Error("a hidden product must leave the cart, and the same change is not announced twice")
	}
	exec(`UPDATE products SET stock_quantity = 1 WHERE id = $1`, coffee)
	if body := get(shopper, store+"/cart"); !strings.Contains(body, "More than is available right now. Choose a smaller quantity.") ||
		!strings.Contains(body, `required value="2"`) || strings.Contains(body, "lowered") {
		t.Error("a quantity above the stock is kept and flagged, never lowered for the shopper")
	}
	if rec := shopper.do(http.MethodGet, store+"/cart/checkout", nil); rec.Code != http.StatusConflict {
		t.Errorf("checkout with a line above the stock: status %d, want 409", rec.Code)
	}
	exec(`UPDATE products SET stock_quantity = 0 WHERE id = $1`, coffee)
	if body := get(shopper, store+"/cart"); !strings.Contains(body, "Cold brew coffee (Large) is sold out") || !strings.Contains(body, "Your cart is empty") {
		t.Error("a sold out line should leave the cart with a reason")
	}
	exec(`UPDATE products SET stock_quantity = 24 WHERE id = $1`, coffee)

	// A box cleared on a phone doesn't stop the other items (#1362).
	delete(shopper.cookies, "aum_cart")
	if body := post("/cart", http.StatusOK, url.Values{"qty_" + coffee: {""}, "qty_" + bagel: {"1"}}); !strings.Contains(body, "Everything bagel") || strings.Contains(body, "Cold brew coffee") {
		t.Error("a blank quantity should add the other items and nothing of its own")
	}
	delete(shopper.cookies, "aum_cart")

	// Remove one saved line; the others stay as shown. The cart lives 24 hours.
	post("/cart", http.StatusOK, add(coffee, "2"))
	post("/cart", http.StatusOK, add(bagel, "1"))
	rec := shopper.do(http.MethodPost, store+"/cart?replace=1&remove="+bagel, url.Values{"qty_" + coffee: {"2"}, "qty_" + bagel: {"1"}})
	page := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(page, "Everything bagel") || !strings.Contains(page, "Cold brew coffee") || !strings.Contains(page, "Remove Cold brew coffee") {
		t.Fatalf("remove: status %d, body %q", rec.Code, page)
	}
	kept := false
	for _, c := range rec.Result().Cookies() {
		kept = kept || (c.Name == "aum_cart" && c.Path == store && c.MaxAge == 86400)
	}
	if !kept {
		t.Errorf("the cart should be saved for the store for 24 hours, got %+v", rec.Result().Cookies())
	}
	if !strings.Contains(page, "24 hours") {
		t.Error("the cart page should say how long the cart is kept")
	}
	if rec := shopper.do(http.MethodPost, store+"/cart?replace=1&remove="+coffee, url.Values{"qty_" + coffee: {"2"}}); !strings.Contains(rec.Body.String(), "Your cart is empty") {
		t.Error("removing the last line should empty the cart")
	}

	// The cart cookie's prices are only hints: a tampered price changes
	// nothing the shopper is charged. Totals come from the database.
	var ws int
	if err := pool.QueryRow(ctx, `SELECT workspace_id FROM products WHERE id = $1`, coffee).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	forged := base64.RawURLEncoding.EncodeToString([]byte(`{"WorkspaceID":` + strconv.Itoa(ws) + `,"Items":[{"ID":` + coffee + `,"Quantity":2}],"Prices":{"` + coffee + `":1}}`))
	shopper.cookies["aum_cart"] = forged
	if body := get(shopper, store+"/cart"); !strings.Contains(body, "$10.00") || strings.Contains(body, "$0.02") {
		t.Error("a tampered cart price must not change the cart total")
	}
	if body := get(shopper, store+"/cart/checkout"); !strings.Contains(body, "$10.00") || strings.Contains(body, "$0.02") {
		t.Error("a tampered cart price must not change the checkout total")
	}

	// A forged cookie asking for 100 of a product with 3 in stock learns
	// nothing about the stock: the line stays at 100 with a note without a
	// number, checkout is refused, and a POST above the stock is refused.
	exec(`UPDATE products SET stock_quantity = 3 WHERE id = $1`, bagel)
	shopper.cookies["aum_cart"] = base64.RawURLEncoding.EncodeToString([]byte(`{"WorkspaceID":` + strconv.Itoa(ws) + `,"Items":[{"ID":` + bagel + `,"Quantity":100}]}`))
	probe := get(shopper, store+"/cart")
	if !strings.Contains(probe, "More than is available right now. Choose a smaller quantity.") || !strings.Contains(probe, `required value="100"`) ||
		strings.Contains(probe, "lowered") || strings.Contains(probe, `value="3"`) || strings.Contains(probe, "from 100") || strings.Contains(probe, " 3 ") {
		t.Error("a quantity above the stock must not reveal or apply the stock figure")
	}
	if rec := shopper.do(http.MethodGet, store+"/cart/checkout", nil); rec.Code != http.StatusConflict {
		t.Errorf("checkout with 100 of a product with 3: status %d, want 409", rec.Code)
	}
	if body := post("/cart?replace=1", http.StatusConflict, add(bagel, "50")); !strings.Contains(body, "have that many Everything bagel") || strings.Contains(body, " 3 ") {
		t.Error("setting a quantity above the stock is refused without a number")
	}

	// A cart page reached from another site may show corrections but does
	// not rewrite the cart; the same visit from this site does.
	for _, c := range []struct {
		site  string
		saves bool
	}{{"cross-site", false}, {"same-origin", true}, {"", true}} {
		req := httptest.NewRequest(http.MethodGet, "https://app.test"+store+"/cart", nil)
		if c.site != "" {
			req.Header.Set("Sec-Fetch-Site", c.site)
		}
		req.AddCookie(&http.Cookie{Name: "aum_cart", Value: base64.RawURLEncoding.EncodeToString([]byte(`{"WorkspaceID":` + strconv.Itoa(ws) + `,"Items":[{"ID":` + honey + `,"Quantity":1}]}`))})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "no longer sells") {
			t.Fatalf("Sec-Fetch-Site %q: status %d, want the cart page with its note", c.site, rec.Code)
		}
		if saved := rec.Header().Get("Set-Cookie") != ""; saved != c.saves {
			t.Errorf("Sec-Fetch-Site %q: cart cookie rewritten = %v, want %v", c.site, saved, c.saves)
		}
	}

	// Page two of a search, with the search kept, and no hidden product.
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, category)
		SELECT workspace_id, 'BULK-' || g, 'Bulk item ' || g, 1, 5, 'active', TRUE, TRUE, 1, 'Bulk' FROM products, generate_series(1, 105) g WHERE id = $1`, coffee)
	articles := func(b string) int { return strings.Count(b, `<article class="commerce-product">`) }
	// A page holds 36 (#1729): 105 products are three pages, the last of 33.
	first := get(shopper, store+"?q=bulk")
	next := regexp.MustCompile(`href="/shop/corner-shop(\?[^"#]+)#products-heading" rel="next"`).FindStringSubmatch(first)
	if articles(first) != 36 || next == nil {
		t.Fatalf("page one: %d products, next link %v", articles(first), next)
	}
	link := html.UnescapeString(next[1])
	if !strings.Contains(link, "q=bulk") || !strings.Contains(link, "page=2") {
		t.Errorf("the search is lost on the next page: %s", link)
	}
	second := get(shopper, store+link)
	third := get(shopper, store+"?q=bulk&page=3")
	if articles(second) != 36 || articles(third) != 33 || strings.Contains(third, `rel="next"`) || strings.Contains(first+second+third, "Oat milk") {
		t.Errorf("pages two and three: %d and %d products (want 36 and 33), or a hidden product shown", articles(second), articles(third))
	}
}
