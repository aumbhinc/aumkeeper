package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A store shows the pictures of published products, and no others.
func TestStorefrontPhotos(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "shops.app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_photos")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "photo-owner@example.test")
	ws := owner.Workspace.ID
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx,
		domain.Product{WorkspaceID: ws, Name: "Coffee", SKU: "COF", Price: 12, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(on bool) {
		t.Helper()
		if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: on, PriceCents: 1000, Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	publish(true)
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "coffee-shop", DisplayName: "Coffee Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO product_images (product_id, workspace_id, content_type, data, width, height, thumb)
		VALUES ($1, $2, 'image/png', 'full', 1, 1, 'small')`, p.ID, ws); err != nil {
		t.Fatal(err)
	}

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	get := func(url string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		return rec
	}
	photo := "/shop/coffee-shop/photo/" + strconv.Itoa(p.ID)

	if body := get("https://app.test/shop/coffee-shop").Body.String(); !strings.Contains(body, photo+"?v=") {
		t.Fatal("catalog should show the picture")
	}
	for _, host := range []string{"https://app.test", "https://coffee-shop.shops.app.test"} {
		rec := get(host + photo)
		if rec.Code != http.StatusOK || rec.Body.String() != "small" || rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("%s: status %d, %q %s", host, rec.Code, rec.Body, rec.Header().Get("Content-Type"))
		}
	}
	if rec := get("https://app.test/shop/other-shop/photo/" + strconv.Itoa(p.ID)); rec.Code != http.StatusNotFound {
		t.Fatalf("another store: status %d", rec.Code)
	}
	publish(false)
	if rec := get("https://app.test" + photo); rec.Code != http.StatusNotFound {
		t.Fatalf("unpublished: status %d", rec.Code)
	}
}
