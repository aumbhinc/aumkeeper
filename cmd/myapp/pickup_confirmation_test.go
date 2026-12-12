package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

type sentMail []mail.Message

func (s *sentMail) Send(_ context.Context, m mail.Message) error {
	*s = append(*s, m)
	return nil
}

// A placed pickup order shows a confirmation and emails both sides once.
func TestPickupOrderConfirmation(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_confirmation")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "pickup-owner@example.test")
	ws := owner.Workspace.ID
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx,
		domain.Product{WorkspaceID: ws, Name: "Coffee", SKU: "COF", Price: 12, StockQuantity: 5, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 1000, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	// No contact email, so the store alert goes to the owner.
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "coffee-shop", DisplayName: "Coffee Shop", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	sent := &sentMail{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, sent), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := shopper.do(http.MethodPost, "/shop/coffee-shop/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"2"}}); rec.Code != http.StatusOK {
		t.Fatalf("add to cart: status %d", rec.Code)
	}
	match := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page("/shop/coffee-shop/cart/checkout"))
	if match == nil {
		t.Fatal("checkout has no quote")
	}
	form := url.Values{"quote": {html.UnescapeString(match[1])}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}}
	submit := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/coffee-shop/cart/checkout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	rec := submit()
	if rec.Code != http.StatusCreated {
		t.Fatalf("place order: status %d %s", rec.Code, rec.Body)
	}
	for _, want := range []string{"Order received", "ORD-", "$20.00", "We emailed you a copy"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("confirmation should show %q", want)
		}
	}
	if len(*sent) != 2 {
		t.Fatalf("sent %d emails, want 2", len(*sent))
	}
	alert, receipt := (*sent)[0], (*sent)[1]
	if alert.To != owner.User.Email || !strings.Contains(alert.Body, "555-0100") {
		t.Fatalf("store alert: %+v", alert)
	}
	if receipt.To != "ana@example.test" || !strings.Contains(receipt.Body, "Coffee") || strings.Contains(receipt.Body, "Ana Lee") {
		t.Fatalf("customer copy: %+v", receipt)
	}

	rec = submit()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already placed") || len(*sent) != 2 {
		t.Fatalf("repeat submit: status %d, %d emails", rec.Code, len(*sent))
	}
}
