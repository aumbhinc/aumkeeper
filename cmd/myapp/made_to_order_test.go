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
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TestMadeToOrderMenuItem covers #1158 through the real handlers and router:
// a restaurant adds a dish as "Made to order (don't track stock)" with no
// stock, sees it as made to order rather than out of stock, cannot change its
// stock, and a shopper sees it as available and can order it.
func TestMadeToOrderMenuItem(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "made_to_order")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@made-to-order.example")
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, repository.Storefront{WorkspaceID: owner.Workspace.ID, Slug: "kitchen",
		DisplayName: "Kitchen", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	renderer := render.NewRenderer(loadTemplates(t), false)
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	add := asAccount(owner, handlers.NewAddProductHandler(renderer, svc))
	owner.Role = domain.RoleOwner // as the session sets it
	pages := asAccount(owner, handlers.NewProductsHandler(renderer, svc))
	send := func(h http.Handler, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// The form offers the checkbox.
	if body := send(add, http.MethodGet, "/addproduct", nil).Body.String(); !strings.Contains(body, `name="madeToOrder"`) || !(strings.Contains(body, "Made to order (don&#39;t track stock)") || strings.Contains(body, "Made to order (don't track stock)")) {
		t.Error("the add product form should offer 'Made to order (don't track stock)'")
	}

	// A dish with no stock is accepted when it is made to order; the stock
	// fields are not required.
	form := url.Values{"name": {"Pad thai"}, "price": {"12.00"}, "status": {"active"}, "madeToOrder": {"1"}}
	if rec := send(add, http.MethodPost, "/addproduct", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("add a made-to-order dish: status %d, body %q", rec.Code, rec.Body.String())
	}
	var dish int
	var tracked bool
	var stock int
	if err := pool.QueryRow(ctx, `SELECT id, track_stock, stock_quantity FROM products WHERE name = 'Pad thai'`).Scan(&dish, &tracked, &stock); err != nil {
		t.Fatal(err)
	}
	if tracked || stock != 0 {
		t.Fatalf("dish: track_stock=%v stock=%d, want false and 0", tracked, stock)
	}

	// From a new sale, a tracked product still needs stock; a dish does not.
	sale := url.Values{"name": {"Soup"}, "price": {"5.00"}, "status": {"active"}}
	if rec := send(add, http.MethodPost, "/addproduct?next=order", sale); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter at least 1 in stock") {
		t.Fatalf("tracked product from a sale with no stock: status %d", rec.Code)
	}
	sale.Set("madeToOrder", "1")
	if rec := send(add, http.MethodPost, "/addproduct?next=order", sale); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/addorder?product=") {
		t.Fatalf("dish from a sale: status %d, redirect %q", rec.Code, rec.Header().Get("Location"))
	}

	// The product list and page say made to order, not out of stock.
	list := send(pages, http.MethodGet, "/products", nil).Body.String()
	if !strings.Contains(list, `<span class="stock">Made to order</span>`) || strings.Contains(list, `class="stock out"`) {
		t.Error("the products list should say Made to order and not Out of stock")
	}
	detail := send(pages, http.MethodGet, "/products/"+strconv.Itoa(dish), nil)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), "made to order, so its stock is not tracked") {
		t.Errorf("product page: status %d", detail.Code)
	}
	// Its stock cannot be changed.
	change := url.Values{"reason": {"received"}, "quantity": {"5"}}
	if rec := send(pages, http.MethodPost, "/products/"+strconv.Itoa(dish)+"/stock", change); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("changing a made-to-order product's stock: status %d, want 422", rec.Code)
	}
	if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, dish).Scan(&stock); err != nil || stock != 0 {
		t.Fatalf("stock after a refused change: %d, err %v", stock, err)
	}

	// Just gone online, a kitchen with nothing but dishes is sent to its first
	// sale, never to a stock count it can't make.
	var first *httptest.ResponseRecorder
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = false WHERE workspace_id = $1`, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	live := buildRoutes(renderer, pool)
	token := strings.Repeat("w", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "https://app.test/start/live", nil)
	req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: token})
	first = httptest.NewRecorder()
	live.ServeHTTP(first, req)
	if body := first.Body.String(); first.Code != http.StatusOK || strings.Contains(body, "Add stock for") || !strings.Contains(body, "Record your first sale") {
		t.Errorf("after going online: %d; a dish must not need stock", first.Code)
	}

	// The storefront shows it as available, takes it in the cart and at
	// checkout, though nothing is in stock.
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published = true, online_pickup = true, online_price = 12 WHERE id = $1`, dish); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(renderer, pool), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	store := "/shop/kitchen"
	tiles := shopper.page(store)
	if !strings.Contains(tiles, ">Available</p>") || strings.Contains(tiles, ">Sold out</p>") || !strings.Contains(tiles, `name="qty_`+strconv.Itoa(dish)+`"`) {
		t.Error("a made-to-order dish should show Available with a quantity box")
	}
	// Its own page, opened from a shared link, says the same (review of #1161).
	if body := shopper.page(store + "/p/" + strconv.Itoa(dish)); !strings.Contains(body, ">Available</p>") || strings.Contains(body, "Sold out") || !strings.Contains(body, "Add to cart") {
		t.Error("the made-to-order dish's own page should show Available with Add to cart")
	}
	if rec := shopper.do(http.MethodPost, store+"/cart", url.Values{"qty_" + strconv.Itoa(dish): {"3"}}); rec.Code != http.StatusOK {
		t.Fatalf("add a made-to-order dish to the cart: status %d", rec.Code)
	}
	if body := shopper.page(store + "/cart"); !strings.Contains(body, "Pad thai") || strings.Contains(body, "sold out") {
		t.Error("the cart should keep the made-to-order dish")
	}
	if rec := shopper.do(http.MethodGet, store+"/cart/checkout", nil); rec.Code != http.StatusOK {
		t.Errorf("checkout of a made-to-order dish: status %d, want 200", rec.Code)
	}

	// The kitchen runs out: one tap takes the dish off sale everywhere, and
	// one more puts it back.
	page := "/products/" + strconv.Itoa(dish)
	if body := send(pages, http.MethodGet, page, nil).Body.String(); !strings.Contains(body, "Mark sold out") || !strings.Contains(body, "Food cost (your estimate)") ||
		!strings.Contains(body, "Profit is incomplete") || strings.Contains(body, "cost recorded when each sold") ||
		!strings.Contains(body, "No estimate yet, so the margin is missing") {
		t.Error("a dish's page should offer Mark sold out, call its cost an estimate and its profit and margin incomplete (founder decision, 25 Dec 2026)")
	}
	member := owner
	member.Role = domain.RoleMember
	if rec := send(asAccount(member, handlers.NewProductsHandler(renderer, svc)), http.MethodPost, page+"/sold-out", url.Values{"soldOut": {"1"}}); rec.Code != http.StatusForbidden {
		t.Errorf("staff took a dish off sale: %d", rec.Code)
	}
	if rec := send(pages, http.MethodPost, page+"/sold-out", url.Values{"soldOut": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("mark sold out: %d", rec.Code)
	}
	if body := send(pages, http.MethodGet, "/products", nil).Body.String(); !strings.Contains(body, "Sold out for now") {
		t.Error("the products list should say Sold out for now")
	}
	if body := shopper.page(store + "/p/" + strconv.Itoa(dish)); !strings.Contains(body, "Sold out") || strings.Contains(body, "Add to cart") {
		t.Error("a sold-out dish should not be orderable from its page")
	}
	if tiles := shopper.page(store); !strings.Contains(tiles, ">Sold out</p>") {
		t.Error("the store should show the dish as sold out")
	}
	if body := shopper.page(store + "/cart"); !strings.Contains(strings.ToLower(body), "sold out") {
		t.Error("a cart that already holds the dish should say it is sold out")
	}
	if rec := send(pages, http.MethodPost, page+"/sold-out", url.Values{"soldOut": {"0"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("put back on sale: %d", rec.Code)
	}
	if body := shopper.page(store + "/p/" + strconv.Itoa(dish)); !strings.Contains(body, "Add to cart") {
		t.Error("the dish should be back on sale")
	}
}
