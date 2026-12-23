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
	"aumkeeper/internal/services"
)

// #1304: a restaurant's online store calls its list the Menu; a shop's
// store keeps its own heading.
func TestStoreMenuHeadingForRestaurants(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_menu_heading")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := func(email, slug, industry string) {
		t.Helper()
		acct := newAccount(t, ctx, pool, email)
		ws := acct.Workspace.ID
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET industry = $2 WHERE id = $1`, ws, industry); err != nil {
			t.Fatal(err)
		}
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, 'ITEM', 'Item', 10, 5, 'active', true, true, 10) RETURNING id`, ws).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: slug, DisplayName: slug, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := repository.SetStorefrontLive(ctx, pool, ws, true); err != nil {
			t.Fatal(err)
		}
	}
	store("menu-restaurant@example.test", "curry-house", services.IndustryRestaurant)
	store("menu-retail@example.test", "corner-shop", "Retail")

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	page := func(slug string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://app.test/shop/"+slug, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", slug, rec.Code)
		}
		return rec.Body.String()
	}
	if body := page("curry-house"); !strings.Contains(body, `<h2 id="products-heading">Menu</h2>`) {
		t.Error("restaurant store should title its list Menu")
	}
	if body := page("corner-shop"); strings.Contains(body, `<h2 id="products-heading">Menu</h2>`) || !strings.Contains(body, `<h2 id="products-heading">Choose what you need</h2>`) {
		t.Error("retail store should keep its heading")
	}
}
