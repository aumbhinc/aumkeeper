package main

import (
	"context"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/chromedp/chromedp"
)

// The page's script writes the Add to cart total in the store's currency, on
// both store layouts, the way the server writes the prices (#1335).
func TestAddToCartTotalCurrencyInBrowser(t *testing.T) {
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
	pool := isolatedPool(t, ctx, dbURL, "e2e_cart_total_currency")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, slug := range []string{"dollars", "rupees"} {
		ws := newAccount(t, ctx, pool, slug+"@example.test").Workspace.ID
		if slug == "rupees" {
			exec(`UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, ws)
		}
		exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price, category)
			VALUES ($1, 'CARPET', 'Carpet', 61728.25, 5, 'active', true, true, 61728.25, 'Rugs')`, ws)
		if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: slug, DisplayName: slug, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := repository.SetStorefrontLive(ctx, pool, ws, true); err != nil {
			t.Fatal(err)
		}
	}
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

	for _, theme := range []string{`{}`, `{"hero":{},"layout":"kitchen"}`} {
		exec(`UPDATE storefronts SET theme = $1::jsonb`, theme)
		for slug, want := range map[string]string{
			"dollars": "Add 2 to cart · $123456.50",
			"rupees":  "Add 2 to cart · Rs 1,23,456.50",
		} {
			var got string
			if err := chromedp.Run(bctx, chromedp.Navigate(base+"/shop/"+slug), chromedp.Evaluate(`(function () {
				var i = document.querySelector("input[data-cents]");
				i.value = "2";
				i.dispatchEvent(new Event("input", { bubbles: true }));
				return document.getElementById("add-to-cart").textContent;
			})()`, &got)); err != nil {
				t.Fatalf("%s, theme %s: %v", slug, theme, err)
			}
			if got != want {
				t.Errorf("%s, theme %s: button says %q, want %q", slug, theme, got, want)
			}
		}
	}
}
