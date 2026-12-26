package main

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An owner who sells only online is asked about tax on the Online store page
// and can answer without opening New sale (#1459). Orders already placed stay
// as they were, no rate is ever filled in, and "I charge none" is an answer.
func TestOnlineOnlyOwnerSetsTaxWithoutNewSale(t *testing.T) {
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	b, acct, pool := currencyOwner(t, ctx, "e2e_online_tax", "US", "USD")
	b.app = secureHandler(buildRoutesWithMailer(nprRenderer(t), pool, &sentMail{}), false)
	ws := acct.Workspace.ID
	p, err := services.NewProductService(repository.NewProductRepository(repository.New(pool))).CreateProduct(ctx,
		domain.Product{WorkspaceID: ws, SKU: "PIE", Name: "Pie", Price: 10, Cost: 4, StockQuantity: 9})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "pies", DisplayName: "Pies", PickupAddress: "1 Main St",
		PublicPhone: "555-0101", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 1000, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	asked := func() bool { return strings.Contains(b.page("/online-store"), `data-check="tax"`) }
	order := func(want string) {
		t.Helper()
		shopper := &browser{t: t, app: b.app, cookies: map[string]string{}}
		shopper.do(http.MethodPost, "/shop/pies/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"1"}})
		page := shopper.page("/shop/pies/cart/checkout")
		m := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no quote:\n%s", page)
		}
		if placed := shopper.do(http.MethodPost, "/shop/pies/cart/checkout", url.Values{"quote": {html.UnescapeString(m[1])},
			"name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}}).Body.String(); !strings.Contains(placed, want) {
			t.Errorf("order placed: no %q", want)
		}
	}
	totals := func() (out string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT string_agg(tax || '/' || total, ' ' ORDER BY id) FROM orders WHERE workspace_id = $1`, ws).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if page := b.page("/online-store"); !strings.Contains(page, `data-check="tax"`) || !strings.Contains(page, `href="/settings/business"`) ||
		!strings.Contains(page, "charge no sales tax until you set a rate") {
		t.Error("the Online store page doesn't ask about tax")
	}
	if page := b.page("/dashboard"); !strings.Contains(page, `href="/settings/business"`) {
		t.Error("the dashboard doesn't link to Business settings")
	}
	if page := b.page("/settings/business"); strings.Contains(page, "Use 8") || !strings.Contains(page, "None charged") {
		t.Error("a US owner is offered a rate, or isn't told none is charged")
	}
	order("$10.00")

	// "I charge none" stops the question and charges nothing.
	saveSettings(b, "registration", "not_registered")
	if asked() {
		t.Error("still asked after answering that no tax is charged")
	}
	order("$10.00")

	saveSettings(b, "registration", "registered", "rate", "8.25")
	if asked() {
		t.Error("still asked after setting a rate")
	}
	order("$10.83")
	if got, want := totals(), "0.00/10.00 0.00/10.00 0.83/10.83"; got != want {
		t.Errorf("orders %q, want %q", got, want)
	}
}
