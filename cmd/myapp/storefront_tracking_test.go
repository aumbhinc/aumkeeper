package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Turning a storefront off stops new orders but keeps every existing
// guest's order status reachable (#697).
func TestTurnedOffStorefrontKeepsOrderTracking(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "shops.aumkeeper.test")

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_storefront_tracking")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "tracking@example.test")
	store := repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: "paused-shop", DisplayName: "Paused Shop", PickupAddress: "12 Main St", Enabled: true}
	if err := repository.SaveStorefront(ctx, pool, store.WorkspaceID, store); err != nil {
		t.Fatal(err)
	}
	product, err := repository.NewProductRepository(repository.New(pool)).Create(ctx, domain.Product{
		WorkspaceID: store.WorkspaceID, SKU: "TEA", Name: "Green Tea", Category: "Grocery",
		Unit: "each", StockQuantity: 10, Status: domain.ProductStatusActive,
	}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, store.WorkspaceID, product.ID, repository.OnlinePublishing{Published: true, PriceCents: 1200, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	order, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
		WorkspaceID: store.WorkspaceID, Slug: store.Slug, Name: "Ana Lee", Email: "ana@example.test", Phone: "555-0100",
		Token: strings.Repeat("p", 40), ExpectedCents: 1200, UnitPrices: []int64{1200},
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}},
	})
	if err != nil {
		t.Fatalf("place pickup order: %v", err)
	}
	token, err := repository.IssuePickupStatusLink(ctx, pool, store.WorkspaceID, order.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	store.Enabled = false
	if err := repository.SaveStorefront(ctx, pool, store.WorkspaceID, store); err != nil {
		t.Fatal(err)
	}

	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	const host = "paused-shop.shops.aumkeeper.test"
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	get := func(path string) *httptest.ResponseRecorder {
		return serve(httptest.NewRequest(http.MethodGet, "https://"+host+path, nil))
	}

	for _, path := range []string{"/", "/shop/paused-shop", "/shop/paused-shop/cart", "/shop/paused-shop/cart/checkout"} {
		if rec := get(path); rec.Code != http.StatusNotFound {
			t.Errorf("turned-off store still serves %s: %d", path, rec.Code)
		}
	}

	status := get(handlers.PickupStatusPath(store.Slug, token))
	page := status.Body.String()
	if status.Code != http.StatusOK || !strings.Contains(page, "Paused Shop") {
		t.Fatalf("status link after turning the store off: %d", status.Code)
	}
	if strings.Contains(page, "Back to the store") {
		t.Error("status page links back to a store that is turned off")
	}

	if rec := get("/shop/paused-shop/order"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Find your order") {
		t.Fatalf("recovery page after turning the store off: %d", rec.Code)
	}
	form := url.Values{"email": {"ana@example.test"}, "order": {""}}
	recover := httptest.NewRequest(http.MethodPost, "https://"+host+"/shop/paused-shop/order/recover", strings.NewReader(form.Encode()))
	recover.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recover.Header.Set("Origin", "https://"+host)
	if rec := serve(recover); rec.Code != http.StatusOK {
		t.Fatalf("link recovery after turning the store off: %d", rec.Code)
	}

	if rec := get("/shop/no-such-shop/order"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown store's order page: %d", rec.Code)
	}
}
