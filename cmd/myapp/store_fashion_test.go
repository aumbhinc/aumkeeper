package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A shopper in a boutique picks a size, taps Buy now and reaches checkout
// with that size once (#1497). Sizes of another business never show.
func TestFashionStoreSizeToCheckout(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_fashion")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	family := func(ws int) (small, medium int) {
		t.Helper()
		var f int64
		if err := pool.QueryRow(ctx, `INSERT INTO product_families (workspace_id, name) VALUES ($1, 'Wrap shirt') RETURNING id`, ws).Scan(&f); err != nil {
			t.Fatal(err)
		}
		add := func(size string, stock int) (id int) {
			if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, family_id, variant)
				VALUES ($1, 'WS-' || $2::text, 'Wrap shirt', 20, $3, 'active', true, true, 20, $4, $2::text) RETURNING id`, ws, size, stock, f).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		return add("S", 0), add("M", 3)
	}
	ws := newAccount(t, ctx, pool, "fashion@example.test").Workspace.ID
	other := newAccount(t, ctx, pool, "fashion-other@example.test").Workspace.ID
	small, medium := family(ws)
	foreign, _ := family(other)
	var scarf int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'SCARF', 'Scarf', 9, 5, 'active', true, true, 9) RETURNING id`, ws).Scan(&scarf); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "test-boutique", DisplayName: "Test Boutique", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET theme = '{"hero":{},"layout":"fashion"}' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}

	shop := shopper.page("/shop/test-boutique")
	if strings.Count(shop, `class="fashion-card"`) != 2 || !strings.Contains(shop, "/p/"+strconv.Itoa(medium)+`">Choose options`) {
		t.Error("the shirt should be one card that opens the size in stock")
	}
	product := shopper.page("/shop/test-boutique/p/" + strconv.Itoa(medium))
	if !strings.Contains(product, "/p/"+strconv.Itoa(small)+`">S · sold out`) || strings.Contains(product, "/p/"+strconv.Itoa(foreign)+`"`) {
		t.Error("the page should list this store's sizes only")
	}
	buy := url.Values{"qty_" + strconv.Itoa(medium): {"1"}}
	for range 2 {
		shopper.expect(http.MethodPost, "/shop/test-boutique/cart?buy=1", buy, "/shop/test-boutique/cart/checkout", "", "")
	}
	if checkout := shopper.page("/shop/test-boutique/cart/checkout"); !strings.Contains(checkout, "Wrap shirt") || !strings.Contains(checkout, "× 1") {
		t.Error("two taps on Buy now should leave one shirt at checkout")
	}
	// A price that changed since is shown before checkout, not skipped.
	if _, err := pool.Exec(ctx, `UPDATE products SET online_price = 25 WHERE id = $1`, medium); err != nil {
		t.Fatal(err)
	}
	another := url.Values{"qty_" + strconv.Itoa(scarf): {"1"}}
	if rec := shopper.do(http.MethodPost, "/shop/test-boutique/cart?buy=1", another); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "changed from $20.00 to $25.00") {
		t.Errorf("Buy now with a changed price in the bag: %d", rec.Code)
	}
}
