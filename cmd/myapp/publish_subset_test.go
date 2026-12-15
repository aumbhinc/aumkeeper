package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestPublishChosenProducts checks two parts of issue 436 through the real
// router: the review counts the whole catalog, not just the page of 100,
// and an owner can put online only the products they ticked after
// reviewing those not yet online. Other businesses' products are never
// touched.
func TestPublishChosenProducts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "publish_subset")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sessions := seedScreenshotData(t, ctx, pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var ws int
	if err := pool.QueryRow(ctx, `SELECT workspace_id FROM products WHERE name = 'Cold brew coffee'`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	// Nothing online yet, and 101 more products without photos, so the
	// catalog runs past one page.
	exec(`UPDATE products SET online_published = FALSE WHERE workspace_id = $1`, ws)
	exec(`INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, status)
		SELECT workspace_id, 'BULK-' || g, 'Bulk item ' || g, 'Bulk', unit, 1.00, 0.50, 5, 'active'
		FROM products, generate_series(1, 101) AS g WHERE name = 'Cold brew coffee'`)
	// A product in another business, which must never be published here.
	other := newAccount(t, ctx, pool, "other-owner@example.test")
	var foreign int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, status)
		VALUES ($1, 'OTHER-1', 'Other shop item', '', 'each', 3.00, 1.00, 5, 'active') RETURNING id`, other.Workspace.ID).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	id := func(name string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND name = $2`, ws, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	online := func(name string) bool {
		t.Helper()
		var on bool
		if err := pool.QueryRow(ctx, `SELECT online_published FROM products WHERE name = $1`, name).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	do := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(form.Encode()))
		req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: sessions["owner"]})
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "https://app.test")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	page := func(path string) string {
		t.Helper()
		rec := do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	// 105 active products, none with a photo: all 105 are counted, though
	// the page shows 100.
	if body := page("/online-store/products"); !strings.Contains(body, "105 to double-check") {
		t.Error("the review does not count the whole catalog (want 105 to double-check)")
	}
	waiting := page("/online-store/products?show=waiting")
	if !strings.Contains(waiting, `id="publish-picked"`) || strings.Count(waiting, `name="pick"`) != 100 ||
		!strings.Contains(waiting, `form="publish-picked" checked`) {
		t.Fatal("the not-yet-online review should offer each product as a ticked choice for Sell the chosen ones")
	}

	coffee, bagel, honey := id("Cold brew coffee"), id("Everything bagel"), id("Local honey 12 oz")
	rec := do(http.MethodPost, "/online-store/products", url.Values{"action": {"picked"},
		"pick": {strconv.Itoa(bagel), strconv.Itoa(honey), strconv.Itoa(foreign)}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store/products?added=2" {
		t.Fatalf("sell the chosen ones: %d %q, want 303 to ?added=2", rec.Code, rec.Header().Get("Location"))
	}
	if !online("Everything bagel") || !online("Local honey 12 oz") || online("Cold brew coffee") || online("Other shop item") {
		t.Fatal("only the ticked products of this business should be online")
	}
	_ = coffee

	rec = do(http.MethodPost, "/online-store/products", url.Values{"action": {"picked"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/online-store/products?show=waiting&none=1" {
		t.Fatalf("nothing ticked: %d %q", rec.Code, loc)
	}
	if body := page("/online-store/products?show=waiting&none=1"); !strings.Contains(body, "Tick at least one product") {
		t.Error("nothing ticked: no explanation")
	}
	if rec := do(http.MethodPost, "/online-store/products", url.Values{"action": {"picked"}, "pick": {"abc"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("a bad product ID: status %d, want 400", rec.Code)
	}
}
