package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// recoverFixture places one guest pickup order and returns a function that
// posts to the link recovery form, plus the order number and the mailer.
func recoverFixture(t *testing.T, schema string) (post func(order, email string) *httptest.ResponseRecorder, code string, mailer *captureMailer) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "shops.aumkeeper.test")

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "recover-allowance@example.test")
	store := repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: "allowance-shop", DisplayName: "Allowance Shop", PickupAddress: "12 Main St", Enabled: true}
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
		Token: strings.Repeat("r", 40), ExpectedCents: 1200, UnitPrices: []int64{1200},
		Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 1}},
	})
	if err != nil {
		t.Fatalf("place pickup order: %v", err)
	}
	mailer = &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	const host = "allowance-shop.shops.aumkeeper.test"
	post = func(orderCode, email string) *httptest.ResponseRecorder {
		form := url.Values{"email": {email}, "order": {orderCode}}
		req := httptest.NewRequest(http.MethodPost, "https://"+host+"/shop/allowance-shop/order/recover", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://"+host)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	return post, domain.Order{Number: order.Number}.Code(), mailer
}

// Wrong guesses for someone's address must not use up that address's hourly
// allowance of recovery emails (#526).
func TestRecoverAllowanceNotBurnedByMismatch(t *testing.T) {
	post, code, mailer := recoverFixture(t, "e2e_recover_allowance")
	for i := 0; i < 4; i++ {
		rec := post("ORD-9999", "ana@example.test")
		if rec.Code != http.StatusOK {
			t.Fatalf("mismatched request %d: %d", i+1, rec.Code)
		}
	}
	if len(mailer.sent) != 0 {
		t.Fatalf("mismatched requests sent %d emails", len(mailer.sent))
	}
	rec := post(code, "ana@example.test")
	if rec.Code != http.StatusOK {
		t.Fatalf("matching request: %d", rec.Code)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].To != "ana@example.test" || !strings.Contains(mailer.sent[0].Body, "/shop/allowance-shop/order") {
		t.Fatalf("recovery email after mismatches: %+v", mailer.sent)
	}
}

// A real address still gets at most three links an hour, and the page does
// not change when the fourth is held back.
func TestRecoverAllowanceCapsMatches(t *testing.T) {
	post, code, mailer := recoverFixture(t, "e2e_recover_cap")
	var body string
	for i := 0; i < 3; i++ {
		rec := post(code, "ana@example.test")
		if rec.Code != http.StatusOK {
			t.Fatalf("matching request %d: %d", i+1, rec.Code)
		}
		body = rec.Body.String()
	}
	if len(mailer.sent) != 3 {
		t.Fatalf("sent %d emails for three matching requests, want 3", len(mailer.sent))
	}
	rec := post(code, "ana@example.test")
	if rec.Code != http.StatusOK || rec.Body.String() != body {
		t.Errorf("fourth request answered differently: %d", rec.Code)
	}
	if len(mailer.sent) != 3 {
		t.Errorf("fourth matching request sent an email: %d sent", len(mailer.sent))
	}
}
