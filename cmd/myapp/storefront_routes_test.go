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

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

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
		store := repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: slug, DisplayName: name, Enabled: true}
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

	form := url.Values{"qty_" + strconv.Itoa(productA): {"1"}}
	post := httptest.NewRequest(http.MethodPost, "https://"+shopA+"/shop/shop-a/cart", strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.Header.Set("Origin", "https://"+shopA)
	cart := httptest.NewRecorder()
	app.ServeHTTP(cart, post)
	cookies := cart.Result().Cookies()
	if cart.Code != http.StatusOK || len(cookies) != 1 || cookies[0].Domain != "" {
		t.Fatalf("expected a cart cookie scoped to its host, got status %d", cart.Code)
	}
	checkout := httptest.NewRequest(http.MethodGet, "https://"+shopA+"/shop/shop-a/cart/checkout", nil)
	checkout.AddCookie(cookies[0])
	preview := httptest.NewRecorder()
	app.ServeHTTP(preview, checkout)
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "Apples") {
		t.Fatalf("checkout preview status = %d, expected Shop A's cart", preview.Code)
	}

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
