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
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

func TestStorefrontStylesheetRouting(t *testing.T) {
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "shops.aumkeeper.test")
	t.Chdir("../..")
	app := secureHandler(buildRoutes(nil, nil), false)

	for _, tt := range []struct {
		host, path string
		want       int
	}{
		{"aumkeeper.test", storefrontStylesheet, http.StatusOK},
		{"sample.shops.aumkeeper.test", storefrontStylesheet, http.StatusOK},
		{"sample.shops.aumkeeper.test", storefrontTokens, http.StatusOK},
		{"sample.shops.aumkeeper.test", "/static/css/auth.css", http.StatusNotFound},
		{"shops.aumkeeper.test", storefrontStylesheet, http.StatusNotFound},
	} {
		t.Run(tt.host+tt.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+tt.host+tt.path, nil)
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			marker := ".commerce-page"
			if tt.path == storefrontTokens {
				marker = "--font:"
			}
			if tt.want == http.StatusOK && (!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") ||
				!strings.Contains(rec.Body.String(), marker)) {
				t.Fatal("response did not contain the requested stylesheet")
			}
		})
	}
}

func TestStorefrontHostRouting(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "shops.aumkeeper.test")

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_routes")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	products := repository.NewProductRepository(repository.New(pool))
	createStore := func(slug, name, productName string) (repository.Storefront, int) {
		t.Helper()
		owner := newAccount(t, ctx, pool, slug+"@example.test")
		store := repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: slug, DisplayName: name, PickupAddress: "12 Main St", Enabled: true}
		if err := repository.SaveStorefront(ctx, pool, store.WorkspaceID, store); err != nil {
			t.Fatal(err)
		}
		product, err := products.Create(ctx, domain.Product{
			WorkspaceID: store.WorkspaceID, SKU: "ONLINE", Name: productName, Category: "Grocery",
			Unit: "each", StockQuantity: 10, Status: domain.ProductStatusActive,
		}, domain.User{})
		if err != nil {
			t.Fatal(err)
		}
		publishing := repository.OnlinePublishing{Published: true, PriceCents: 1200, Pickup: true}
		if err := repository.SaveOnlinePublishing(ctx, pool, store.WorkspaceID, product.ID, publishing); err != nil {
			t.Fatal(err)
		}
		return store, product.ID
	}
	storeA, productA := createStore("shop-a", "Store A", "Apples")
	storeB, _ := createStore("shop-b", "Store B", "Blueberries")
	storeC, _ := createStore("shop-c", "Store C", "Cherries")
	logo := domain.ProductImage{ContentType: "image/png", Data: []byte("\x89PNG\r\n\x1a\nshop-logo")}
	for _, s := range []repository.Storefront{storeA, storeC} {
		if err := repository.SaveStorefrontBrand(ctx, pool, s.WorkspaceID, "logo", logo); err != nil {
			t.Fatal(err)
		}
	}
	storeC.Enabled = false
	if err := repository.SaveStorefront(ctx, pool, storeC.WorkspaceID, storeC); err != nil {
		t.Fatal(err)
	}

	t.Run("occupied storefront URL preserves edits", func(t *testing.T) {
		owner := domain.Account{Workspace: &domain.Workspace{ID: storeB.WorkspaceID}, Role: domain.RoleOwner}
		h := asAccount(owner, handlers.NewMerchantStoreHandler(pool, "shops.aumkeeper.test"))
		form := url.Values{
			"slug": {storeA.Slug}, "name": {"Edited storefront"}, "description": {"Draft description"}, "enabled": {"yes"},
		}
		req := httptest.NewRequest(http.MethodPost, "/online-store", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		page := rec.Body.String()
		if rec.Code != http.StatusConflict || !strings.Contains(page, "Choose another.") {
			t.Fatalf("expected a storefront URL conflict with recovery instructions, got %d", rec.Code)
		}
		if !strings.Contains(page, `value="Edited storefront"`) || !strings.Contains(page, "Draft description") {
			t.Fatal("the storefront form lost submitted values")
		}
		if strings.Contains(page, "View live store") {
			t.Fatal("an unsaved URL should not produce storefront links")
		}
	})

	renderer := render.NewRenderer(loadTemplates(t), false)
	app := secureHandler(buildRoutes(renderer, pool), false)
	const shopA = "shop-a.shops.aumkeeper.test"
	const shopB = "shop-b.shops.aumkeeper.test"
	for _, tt := range []struct {
		name, host, path string
		status           int
		want, unwanted   string
	}{
		{"first shop", shopA, "/", http.StatusOK, "Apples", "Blueberries"},
		{"second shop", shopB, "/", http.StatusOK, "Blueberries", "Apples"},
		{"normalized host", "SHOP-A.shops.aumkeeper.test:443", "/", http.StatusOK, "Store A", "Store B"},
		{"legacy link", "aumkeeper.test", "/shop/shop-a", http.StatusOK, "Apples", "Blueberries"},
		{"unknown storefront", "missing.shops.aumkeeper.test", "/", http.StatusNotFound, "", ""},
		{"wildcard base", "shops.aumkeeper.test", "/", http.StatusNotFound, "", ""},
		{"unapproved host", "other.example.test", "/shop/shop-a", http.StatusNotFound, "", ""},
		{"mismatched catalog", shopA, "/shop/shop-b", http.StatusNotFound, "", ""},
		{"mismatched cart", shopA, "/shop/shop-b/cart", http.StatusNotFound, "", ""},
		{"mismatched checkout", shopB, "/shop/shop-a/cart/checkout", http.StatusNotFound, "", ""},
		{"app route on shop host", shopA, "/help", http.StatusNotFound, "", ""},
		{"order lookup on shop host", shopA, "/shop/shop-a/order", http.StatusOK, "Find your order", "Store B"},
		{"bad order link", shopA, "/shop/shop-a/order?t=" + strings.Repeat("x", 43), http.StatusNotFound, "isn't working", "Store B"},
		{"mismatched order lookup", shopB, "/shop/shop-a/order", http.StatusNotFound, "", ""},
		{"logo on its shop host", shopA, "/shop/shop-a/branding/logo", http.StatusOK, "shop-logo", "<html"},
		{"catalog links its logo", shopA, "/", http.StatusOK, "/shop/shop-a/branding/logo", "Store B"},
		{"logo on another shop host", shopB, "/shop/shop-a/branding/logo", http.StatusNotFound, "", ""},
		{"shop without a logo", shopB, "/shop/shop-b/branding/logo", http.StatusNotFound, "", ""},
		{"unknown branding kind", shopA, "/shop/shop-a/branding/favicon", http.StatusNotFound, "", ""},
		{"unpublished shop logo", "shop-c.shops.aumkeeper.test", "/shop/shop-c/branding/logo", http.StatusNotFound, "", ""},
		{"unlisted shop path", shopA, "/shop/shop-a/brandingx/logo", http.StatusNotFound, "", ""},
		// Quote requests (#1192 WP06): the form is a shop path, and a
		// pickup-only product doesn't take requests.
		{"quote form for a pickup-only product", shopA, "/shop/shop-a/ask?product=" + strconv.Itoa(productA), http.StatusNotFound, "taking requests", "Store B"},
		{"mismatched quote form", shopB, "/shop/shop-a/ask?product=" + strconv.Itoa(productA), http.StatusNotFound, "", "taking requests"},
		// Product pages (#1192 WP03): the shared link works on the shop's own
		// host and nowhere else.
		{"product page on its shop host", shopA, "/shop/shop-a/p/" + strconv.Itoa(productA), http.StatusOK, "Apples", "Store B"},
		{"product page on another shop host", shopB, "/shop/shop-a/p/" + strconv.Itoa(productA), http.StatusNotFound, "", "Apples"},
		{"another store's product on this host", shopB, "/shop/shop-b/p/" + strconv.Itoa(productA), http.StatusNotFound, "", "Apples"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Host = tt.host
			req.Header.Set("X-Forwarded-Host", "aumkeeper.test")
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d", rec.Code, tt.status)
			}
			page := rec.Body.String()
			if tt.want != "" && (!strings.Contains(page, tt.want) || strings.Contains(page, tt.unwanted)) {
				t.Fatalf("expected %q and no %q", tt.want, tt.unwanted)
			}
		})
	}

	cartPost := func(host, path string, productID int) *http.Request {
		form := url.Values{"qty_" + strconv.Itoa(productID): {"1"}}
		req := httptest.NewRequest(http.MethodPost, "https://"+host+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://"+host)
		return req
	}
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	const cartA, cartB = "/shop/shop-a/cart", "/shop/shop-b/cart"
	cart := serve(cartPost(shopA, cartA, productA))
	cookies := cart.Result().Cookies()
	if cart.Code != http.StatusOK || len(cookies) != 1 || cookies[0].Domain != "" {
		t.Fatalf("expected a cart cookie scoped to its host, got status %d", cart.Code)
	}
	checkout := httptest.NewRequest(http.MethodGet, "https://"+shopA+cartA+"/checkout", nil)
	checkout.AddCookie(cookies[0])
	preview := serve(checkout)
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "Apples") {
		t.Fatalf("checkout preview status = %d, expected Shop A's cart", preview.Code)
	}

	t.Run("cart and checkout isolation", func(t *testing.T) {
		foreignCart := httptest.NewRequest(http.MethodGet, "https://"+shopB+cartB, nil)
		foreignCart.AddCookie(cookies[0])
		cart := serve(foreignCart)
		if cart.Code != http.StatusOK || !strings.Contains(cart.Body.String(), "Your cart is empty.") {
			t.Fatalf("expected empty cart in the second shop, got %d", cart.Code)
		}

		foreignCheckout := httptest.NewRequest(http.MethodGet, "https://"+shopB+cartB+"/checkout", nil)
		foreignCheckout.AddCookie(cookies[0])
		preview := serve(foreignCheckout)
		if preview.Code != http.StatusSeeOther || preview.Header().Get("Location") != cartB {
			t.Fatalf("expected checkout to redirect to its empty cart, got %d %q", preview.Code, preview.Header().Get("Location"))
		}

		foreignProduct := serve(cartPost(shopB, cartB, productA))
		if foreignProduct.Code != http.StatusConflict || foreignProduct.Header().Get("Set-Cookie") != "" {
			t.Fatalf("expected the second shop to reject the unavailable product, got %d", foreignProduct.Code)
		}
	})

	t.Run("preview write restrictions", func(t *testing.T) {
		crossOrigin := cartPost(shopA, cartA, productA)
		crossOrigin.Header.Set("Origin", "https://elsewhere.example.test")
		cart := serve(crossOrigin)
		if cart.Code != http.StatusForbidden || cart.Header().Get("Set-Cookie") != "" {
			t.Fatalf("expected cross-origin cart update to be rejected, got %d", cart.Code)
		}

		post := httptest.NewRequest(http.MethodPost, "https://"+shopA+cartA+"/checkout", nil)
		post.Header.Set("Origin", "https://"+shopA)
		post.AddCookie(cookies[0])
		checkout := serve(post)
		if checkout.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected checkout to be read-only, got %d", checkout.Code)
		}
	})

	t.Run("shared cart and checkout rate limit", func(t *testing.T) {
		const visitor = "192.0.2.42"
		// Seed a spent budget in both windows so a minute rollover cannot
		// reset the fixture while the two routes are being checked.
		if _, err := pool.Exec(ctx, `
			INSERT INTO rate_limit_hits (key, window_start, hits)
			SELECT $1, date_trunc('minute', now()) + offset_by, 30
			FROM (VALUES (interval '0 seconds'), (interval '1 minute')) AS windows(offset_by)
		`, "shop-write:"+visitor); err != nil {
			t.Fatal(err)
		}
		preview := httptest.NewRequest(http.MethodGet, "https://"+shopA+cartA+"/checkout", nil)
		preview.AddCookie(cookies[0])
		for _, req := range []*http.Request{cartPost(shopA, cartA, productA), preview} {
			req.RemoteAddr = visitor + ":1234"
			rec := serve(req)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" || rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s %s returned %d, want 429 with Retry-After and no cart change", req.Method, req.URL.Path, rec.Code)
			}
		}

		browse := httptest.NewRequest(http.MethodGet, "https://"+shopA+cartA, nil)
		browse.RemoteAddr = visitor + ":1234"
		if rec := serve(browse); rec.Code != http.StatusOK {
			t.Fatalf("expected exhausted visitor to retain its browsing budget, got %d", rec.Code)
		}

		anotherCart := cartPost(shopA, cartA, productA)
		anotherCart.RemoteAddr = "192.0.2.43:1234"
		if rec := serve(anotherCart); rec.Code != http.StatusOK {
			t.Fatalf("expected another visitor to retain its cart budget, got %d", rec.Code)
		}
	})

	storeA.Slug = "renamed-a"
	if err := repository.SaveStorefront(ctx, pool, storeA.WorkspaceID, storeA); err != nil {
		t.Fatal(err)
	}
	storeB.Enabled = false
	if err := repository.SaveStorefront(ctx, pool, storeB.WorkspaceID, storeB); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{shopA, shopB} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("inactive storefront %s returned %d", host, rec.Code)
		}
	}
}
