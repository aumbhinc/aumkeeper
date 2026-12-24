package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A kitchen store with more than 100 products keeps its featured row, its
// category links open whole categories, and the next page skips nothing
// (#1412 review).
func TestKitchenStoreOverOneHundredProducts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_kitchen")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ws := newAccount(t, ctx, pool, "kitchen@example.test").Workspace.ID
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// 120 snacks first, then two hot foods.
	const insert = `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, category)
		SELECT $1::int, $2::text || g, $2::text || ' ' || g, 10, 5, 'active', true, true, 10, $3::text FROM generate_series(1, $4::int) g ORDER BY g`
	exec(insert, ws, "Snack", "Snacks", 120)
	exec(insert, ws, "Wing", "Hot food", 2)
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "fuel-stop", DisplayName: "Fuel Stop", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SetStorefrontLive(ctx, pool, ws, true); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE storefronts SET theme = '{"hero":{},"layout":"kitchen","featured":"Hot food"}' WHERE workspace_id = $1`, ws)

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	page := func(query string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://app.test/shop/fuel-stop"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: status %d", query, rec.Code)
		}
		return rec.Body.String()
	}
	first := page("")
	for _, want := range []string{">Featured</span>", ">Wing 1</a>", ">Wing 2</a>", ">Snack 98</a>",
		`href="/shop/fuel-stop?category=Snacks"`, `href="/shop/fuel-stop?category=Hot&#43;food"`} {
		if !strings.Contains(first, want) {
			t.Errorf("first page lacks %q", want)
		}
	}
	// One cart form takes at most 100 items.
	if n := strings.Count(first, `name="qty_`); n != 100 {
		t.Errorf("first page has %d items, want 100", n)
	}
	_, rest, _ := strings.Cut(first, `href="?after=`)
	after, _, _ := strings.Cut(rest, `"`)
	if second := page("?after=" + after); !strings.Contains(second, ">Snack 99</a>") || !strings.Contains(second, ">Snack 120</a>") {
		t.Error("the next page skips products")
	}
}
