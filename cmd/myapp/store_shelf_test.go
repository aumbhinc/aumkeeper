package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestStoreShelf checks the standard store page with a large imported
// catalog (#1729) through the real router: what can be ordered comes first,
// a page holds 36 products, the pager keeps the search and category, every
// category has a tile, a product without a photo shows a drawing and never
// a letter, and "Ready to order" lists only what a cart will take. Nothing
// here invents stock: a product nobody counted stays "Not available online
// yet" and has no quantity box.
func TestStoreShelf(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "store_shelf")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seedScreenshotData(t, ctx, pool) // Corner Shop: coffee, bagel and honey online and in stock
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// 2,000 imported products in six departments. Nobody has counted them,
	// except five.
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, category)
		SELECT workspace_id, 'IMP-' || g, 'Imported item ' || lpad(g::text, 4, '0'), 2, 0, 'active', TRUE, TRUE, 2,
			(ARRAY['Soda','Candy','Ice Cream','Ice','High Grocery','Merchandise'])[1 + g % 6]
		FROM products, generate_series(1, 2000) g WHERE name = 'Cold brew coffee'`)
	exec(`UPDATE products SET stock_quantity = 5 WHERE sku IN ('IMP-8', 'IMP-400', 'IMP-1203', 'IMP-1999', 'IMP-2')`)

	// Published but missing an online price. Stock and a regular price
	// must not put this item in the page, totals or Soda tile (#1729).
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, category)
		SELECT workspace_id, 'NO-PRICE', 'Unpriced soda', 2, 9, 'active', TRUE, TRUE, NULL, 'Soda'
		FROM products WHERE name = 'Cold brew coffee'`)

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	get := func(query string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://app.test/shop/corner-shop"+query, nil))
		return rec.Code, rec.Body.String()
	}
	page := func(query string) string {
		t.Helper()
		code, body := get(query)
		if code != http.StatusOK {
			t.Fatalf("%q: status %d", query, code)
		}
		return body
	}
	articles := func(b string) int { return strings.Count(b, `<article class="commerce-product">`) }
	boxes := func(b string) int { return strings.Count(b, `name="qty_`) }

	for _, q := range []string{"?q=unpriced", "?q=unpriced&show=ready"} {
		if body := page(q); articles(body) != 0 || strings.Contains(body, "Unpriced soda") {
			t.Errorf("%q lists a product with no online price", q)
		}
	}

	// Page one: 36 products, the eight that can be ordered first.
	start := time.Now()
	first := page("")
	took := time.Since(start)
	t.Logf("first page of 2,003 products: %v", took)
	if took > 3*time.Second {
		t.Errorf("the first page of a 2,000-product store took %v", took)
	}
	if articles(first) != 36 || boxes(first) != 8 {
		t.Fatalf("page one: %d products, %d can be ordered; want 36 and 8", articles(first), boxes(first))
	}
	if cut := strings.Index(first, "Not available online yet"); cut < 0 || boxes(first[:cut]) != 8 {
		t.Error("what can be ordered must come before what can't")
	}
	if strings.Contains(first, "Sold out") {
		t.Error("a product nobody counted is not sold out")
	}
	if regexp.MustCompile(`<div class="commerce-photo[^>]*>\s*[\pL\pN]\s*</div>`).MatchString(first) {
		t.Error("a product without a photo shows a letter")
	}
	for _, want := range []string{
		`>Shop by category</h2>`,
		`href="/shop/corner-shop?category=Soda#products-heading"`,
		`href="/shop/corner-shop?category=Ice&#43;Cream#products-heading"`,
		`#food-icon-bottle`, `#food-icon-icecream`, `#food-icon-ice"`, `#food-icon-candy`, `#food-icon-basket`, `#food-icon-tag`,
		`href="/shop/corner-shop?show=ready"`,
		`>1–36 of 2003<`,
		`href="/shop/corner-shop?page=2#products-heading" rel="next"`,
	} {
		if !strings.Contains(first, want) {
			t.Errorf("page one lacks %q", want)
		}
	}
	if strings.Contains(first, `rel="prev"`) || strings.Contains(first, "More products") || strings.Contains(first, `content="noindex"`) {
		t.Error("page one has a way back, the old link, or is kept from search engines")
	}

	// Later pages, the last one, and one past it.
	if second := page("?page=2"); articles(second) != 36 || boxes(second) != 0 || !strings.Contains(second, `>37–72 of 2003<`) ||
		!strings.Contains(second, `href="/shop/corner-shop#products-heading" rel="prev"`) {
		t.Error("page two: want 36 products, none to order, and a way back to page one")
	}
	if last := page("?page=56"); articles(last) != 2003-55*36 || strings.Contains(last, `rel="next"`) {
		t.Errorf("last page: %d products, or a next link", articles(last))
	}
	if past := page("?page=57"); articles(past) != 0 || !strings.Contains(past, "no more products") || !strings.Contains(past, `rel="prev"`) {
		t.Error("a page past the last must say so and lead back")
	}
	for _, bad := range []string{"?page=0", "?page=-1", "?page=x", "?page=100001"} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, code)
		}
	}

	// A category: its own count, what can be ordered first, the category
	// kept on the next page.
	ice := page("?category=Ice+Cream")
	if articles(ice) != 36 || boxes(ice) != 2 || !strings.Contains(ice, `>1–36 of 334<`) ||
		!strings.Contains(ice, `href="/shop/corner-shop?category=Ice&#43;Cream&amp;page=2#products-heading" rel="next"`) ||
		!strings.Contains(ice, `href="/shop/corner-shop?category=Ice&#43;Cream#products-heading" aria-current="true"`) {
		t.Errorf("Ice Cream: %d products, %d to order", articles(ice), boxes(ice))
	}
	// A search keeps its words on the next page.
	if found := page("?q=imported"); !strings.Contains(found, `href="/shop/corner-shop?page=2&amp;q=imported#products-heading" rel="next"`) {
		t.Error("the search is lost on the next page")
	}

	// Ready to order: only what a cart takes, with the choice kept.
	ready := page("?show=ready")
	if articles(ready) != 8 || boxes(ready) != 8 || strings.Contains(ready, "Not available online yet") || strings.Contains(ready, "shop-pager") ||
		!strings.Contains(ready, `content="noindex"`) || !strings.Contains(ready, `href="/shop/corner-shop?category=Soda&amp;show=ready#products-heading"`) {
		t.Errorf("ready to order: %d products, %d to order; want 8 and 8", articles(ready), boxes(ready))
	}
	// A tile counts what tapping it lists: every product, or those ready.
	if !strings.Contains(first, `<span class="shop-tile-name">Ice Cream</span><span class="shop-tile-count">334</span>`) ||
		!strings.Contains(ready, `<span class="shop-tile-name">Ice Cream</span><span class="shop-tile-count">2</span>`) ||
		strings.Contains(ready, `<span class="shop-tile-name">Merchandise</span><span class="shop-tile-count">`) {
		t.Error("a tile must count what it lists, and show no number for none")
	}
	// More than six tiles: a phone gets a button for the rest.
	if !strings.Contains(first, `>All 9 categories</span>`) {
		t.Error("the button that opens every category is missing")
	}
	// An old link's page one is page one, word for word.
	if page("?after=121") != first {
		t.Error("an old ?after= link shows a different page one")
	}

	// Another business's store, a product taken offline and one no longer
	// sold never reach this store's pages, tiles or counts (the totals
	// above already could not include them).
	rival := newAccount(t, ctx, pool, "owner@rival-shop.example")
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address) VALUES ($1, 'rival-shop', 'Rival Shop', true, '9 Other St')`, rival.Workspace.ID)
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_price, category)
		SELECT $1, 'RIV-' || g, 'Rival item ' || lpad(g::text, 2, '0'), 3, 0, 'active', TRUE, 3, 'Soda' FROM generate_series(1, 40) g`, rival.Workspace.ID)
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, category)
		SELECT p.workspace_id, v.sku, v.name, 2, 9, v.status, v.published, TRUE, 2, 'Soda'
		FROM products p, (VALUES ('HID-1', 'Hidden offline item', 'active', FALSE), ('HID-2', 'Hidden retired item', 'inactive', TRUE)) v(sku, name, status, published)
		WHERE p.name = 'Cold brew coffee'`)
	for _, q := range []string{"", "?category=Soda", "?q=rival", "?q=hidden", "?show=ready", "?category=Soda&show=ready", "?page=56"} {
		if body := page(q); strings.Contains(body, "Rival item") || strings.Contains(body, "Hidden ") {
			t.Errorf("%q shows another store's product, or one that is not online", q)
		}
	}
	if again := page(""); !strings.Contains(again, `>1–36 of 2003<`) || !strings.Contains(again, `<span class="shop-tile-name">Soda</span><span class="shop-tile-count">333</span>`) {
		t.Error("the counts took in another store's products, or ones that are not online")
	}

	// The rival is a catalogue: 40 products to look at, none sold online.
	// Its first page says so although it is one page of two, and stops
	// saying so when a product on the other page can be ordered for pickup.
	shop := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://app.test"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	if cat := shop("/shop/rival-shop"); articles(cat) != 36 || !strings.Contains(cat, "These items aren’t sold online") || strings.Contains(cat, "Imported item") || strings.Contains(cat, "Ready to order") {
		t.Error("a catalogue of two pages must say its items aren't sold online, and show only its own")
	}
	exec(`UPDATE products SET online_pickup = TRUE WHERE sku = 'RIV-40'`)
	if cat := shop("/shop/rival-shop"); strings.Contains(cat, "These items aren’t sold online") || strings.Contains(cat, "Rival item 40") {
		t.Error("page one of two must not speak for a product on page two")
	}

	// A store that takes no orders now offers no "Ready to order".
	exec(`UPDATE storefronts SET pickup_address = '' WHERE slug = 'corner-shop'`)
	if closed := page(""); strings.Contains(closed, "Ready to order") || boxes(closed) != 0 {
		t.Error("a store that takes no orders offers Ready to order, or a quantity box")
	}
	exec(`UPDATE storefronts SET pickup_address = '12 Main St' WHERE slug = 'corner-shop'`)

	if none := page("?category=Merchandise&show=ready"); articles(none) != 0 || !strings.Contains(none, "can be ordered online right now") {
		t.Error("a category with nothing to order must say so and offer everything")
	}
}
