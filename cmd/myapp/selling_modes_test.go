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

// A priced item that went online from a photo only took quote requests
// (#1499). The owner now sees that and switches the items they choose;
// nothing else changes, prices included, and a shopper can then place an
// order without paying online. Another business's items are never touched.
func TestOwnerTurnsPricedQuoteItemsIntoOrders(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_selling_modes")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "boutique-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "boutique-other@example.test")
	quoteItem := func(ws int, name string, price float64) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_inquiry, online_price)
			VALUES ($1, $2, $2, $3, 5, 'active', true, true, $3) RETURNING id`, ws, name, price).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	dress := quoteItem(owner.Workspace.ID, "Linen dress", 28)
	suit := quoteItem(owner.Workspace.ID, "Made-to-measure suit", 300)
	unpriced := quoteItem(owner.Workspace.ID, "Alterations", 0)
	foreign := quoteItem(other.Workspace.ID, "Foreign scarf", 9)
	store := repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: "test-boutique", DisplayName: "Test Boutique", Enabled: true}
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, store); err != nil {
		t.Fatal(err)
	}

	publishing := asAccount(owner, handlers.NewPublishingHandler(pool))
	office := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		publishing.ServeHTTP(rec, req)
		return rec
	}
	mode := func(id int) string {
		t.Helper()
		var p repository.OnlinePublishing
		if err := pool.QueryRow(ctx, `SELECT online_pickup, online_inquiry FROM products WHERE id = $1`, id).Scan(&p.Pickup, &p.Inquiry); err != nil {
			t.Fatal(err)
		}
		return p.Mode()
	}

	// The page names the priced items only, says the address is missing, and
	// changes nothing by itself.
	page := office(http.MethodGet, "/online-store/products", nil).Body.String()
	_, offer, _ := strings.Cut(page, `id="quote-items-h"`)
	offer, _, _ = strings.Cut(offer, "</form>")
	for _, want := range []string{"Linen dress · $28.00", "Made-to-measure suit · $300.00", "no public pickup address"} {
		if !strings.Contains(offer, want) {
			t.Errorf("the offer lacks %q", want)
		}
	}
	if strings.Contains(offer, "Alterations") || strings.Contains(offer, "checked") || strings.Contains(page, "Foreign scarf") {
		t.Error("the offer lists an unpriced or foreign item, or ticks one for the owner")
	}
	if mode(dress) != repository.SellQuote {
		t.Fatal("opening the page changed how an item is sold")
	}

	// Only the ticked, priced, own item changes.
	rec := office(http.MethodPost, "/online-store/products", url.Values{"action": {"take-orders"},
		"pick": {strconv.Itoa(dress), strconv.Itoa(unpriced), strconv.Itoa(foreign)}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/online-store/products?ordering=1" {
		t.Fatalf("take orders: %d %q", rec.Code, loc)
	}
	for id, want := range map[int]string{dress: repository.SellOrder, suit: repository.SellQuote, unpriced: repository.SellQuote, foreign: repository.SellQuote} {
		if got := mode(id); got != want {
			t.Errorf("product %d is sold by %q, want %q", id, got, want)
		}
	}
	var cents int64
	if err := pool.QueryRow(ctx, `SELECT (online_price*100)::bigint FROM products WHERE id = $1`, dress).Scan(&cents); err != nil || cents != 2800 {
		t.Fatalf("price after the switch: %d (%v)", cents, err)
	}

	// An item that looks like tobacco is never in the list, and the page says
	// so. Ticked anyway, it stays quote-only, and the count shown is what
	// changed (#1594).
	cigs, scarf := quoteItem(owner.Workspace.ID, "Marlboro Red", 9), quoteItem(owner.Workspace.ID, "Wool scarf", 12)
	page = office(http.MethodGet, "/online-store/products", nil).Body.String()
	_, offer, _ = strings.Cut(page, `id="quote-items-h"`)
	offer, _, _ = strings.Cut(offer, "</form>")
	if strings.Contains(offer, "Marlboro") || !strings.Contains(offer, "Wool scarf") || !strings.Contains(page, "1 item that takes quotes looks like tobacco") {
		t.Error("the look-alike should be left out of the list, and the page should say so")
	}
	loc := office(http.MethodPost, "/online-store/products", url.Values{"action": {"take-orders"},
		"pick": {strconv.Itoa(cigs), strconv.Itoa(scarf)}}).Header().Get("Location")
	if mode(cigs) != repository.SellQuote || mode(scarf) != repository.SellOrder {
		t.Errorf("after the bulk step cigarettes are sold by %q and the scarf by %q", mode(cigs), mode(scarf))
	}
	if shown := office(http.MethodGet, loc, nil).Body.String(); !strings.Contains(shown, "Items now set to order instead of a quote: 1.") {
		t.Errorf("the owner should be told 1 item changed (at %s)", loc)
	}

	// One product at a time: show only, and a price is needed to sell.
	save := func(id int, m, price string) string {
		return office(http.MethodPost, "/online-store/products", url.Values{"id": {strconv.Itoa(id)}, "price": {price}, "published": {"on"}, "mode": {m}}).Header().Get("Location")
	}
	if loc := save(suit, "show", "300"); loc != "/online-store/products" || mode(suit) != repository.SellShow {
		t.Fatalf("show only: %q, %q", loc, mode(suit))
	}
	if loc := save(unpriced, "order", "0"); !strings.Contains(loc, "problem=free") || mode(unpriced) != repository.SellQuote {
		t.Fatalf("order without a price: %q, %q", loc, mode(unpriced))
	}
	if loc := save(suit, "gift", "300"); !strings.Contains(loc, "problem=offer") || mode(suit) != repository.SellShow {
		t.Fatalf("unknown mode: %q", loc)
	}

	// With an address the shopper orders the dress and pays at pickup.
	store.PickupAddress = "1 Main St"
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, store); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	shop := shopper.page("/shop/test-boutique")
	if !strings.Contains(shop, `name="qty_`+strconv.Itoa(dress)+`"`) || strings.Contains(shop, "/ask?product="+strconv.Itoa(dress)) {
		t.Error("the dress should be ordered, not quoted")
	}
	if strings.Contains(shop, `name="qty_`+strconv.Itoa(suit)+`"`) || strings.Contains(shop, "/ask?product="+strconv.Itoa(suit)) || !strings.Contains(shop, "Made-to-measure suit") {
		t.Error("the show-only suit should be listed with no way to order or ask")
	}
	if found := shopper.page("/shop/test-boutique?q=suit"); strings.Contains(found, "aren’t sold online") || strings.Contains(found, "Sold out") {
		t.Error("finding only a show-only item must not say the store sells nothing online")
	}
	shopper.do(http.MethodPost, "/shop/test-boutique/cart", url.Values{"qty_" + strconv.Itoa(dress): {"1"}})
	checkout := shopper.page("/shop/test-boutique/cart/checkout")
	_, quote, _ := strings.Cut(checkout, `name="quote" value="`)
	quote, _, _ = strings.Cut(quote, `"`)
	contact := url.Values{"quote": {quote}, "name": {"Ana"}, "email": {"ana@example.test"}, "phone": {"555-010-0199"}}
	if rec := shopper.do(http.MethodPost, "/shop/test-boutique/cart/checkout", contact); rec.Code != http.StatusCreated {
		t.Fatalf("place order: %d", rec.Code)
	}
	// A second tap is the same order.
	shopper.do(http.MethodPost, "/shop/test-boutique/cart/checkout", contact)
	var orders int
	var status string
	if err := pool.QueryRow(ctx, `SELECT count(*), min(status) FROM orders WHERE workspace_id = $1`, owner.Workspace.ID).Scan(&orders, &status); err != nil || orders != 1 || status != "open" {
		t.Fatalf("orders after two submits: %d %q (%v), want 1 open", orders, status, err)
	}
}
