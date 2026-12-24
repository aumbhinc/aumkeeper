package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An order placed to be paid later takes stock at once. However many sales
// follow, it must stay on the Orders page until it is fulfilled or cancelled,
// and every older order must be reachable by paging or a link (#1488).
func TestOldOpenOrderStaysReachable(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_old_open_order")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "old-order-owner@example.test")
	owner.Role = domain.RoleOwner
	stranger := newAccount(t, ctx, pool, "old-order-stranger@example.test")
	stranger.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	repos := repository.New(pool)
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	ana, err := services.NewCustomerService(repository.NewCustomerRepository(repos)).CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Ana", LastName: "Waits"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := services.NewProductService(repository.NewProductRepository(repos)).CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 50})
	if err != nil {
		t.Fatal(err)
	}
	place := func() domain.Order {
		t.Helper()
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: ana.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	oldOpen, oldDone, oldPickup := place(), place(), place()
	if err := orders.SetOrderStatus(ctx, ws, oldDone.ID, domain.OrderStatusFulfilled); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE orders SET channel = 'online_pickup' WHERE id = $1`, oldPickup.ID)
	// 450 newer fulfilled sales, numbers 4 to 453.
	exec(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total)
		SELECT $1, 3 + g, $2, CURRENT_DATE, 'fulfilled', 5, 5 FROM generate_series(1, 450) g`, ws, ana.ID)

	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false), orders, nil, nil, nil)
	do := func(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	page := func(acct domain.Account, path string) string {
		t.Helper()
		rec := do(acct, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	listed := func(body string, o domain.Order) bool {
		return strings.Contains(body, fmt.Sprintf(`class="item %s" data-id="%d"`, "open", o.ID)) ||
			strings.Contains(body, fmt.Sprintf(`class="item %s" data-id="%d"`, "fulfilled", o.ID))
	}
	rows := func(body string) int { return strings.Count(body, `<button type="button" class="item `) }

	// The newest page: 200 orders and the two old open ones, with controls.
	first := page(owner, "/orders")
	statusPath := fmt.Sprintf("/orders/%d/status", oldOpen.ID)
	if !listed(first, oldOpen) || !listed(first, oldPickup) || !strings.Contains(first, statusPath) {
		t.Error("the old open orders are not on the Orders page")
	}
	if listed(first, oldDone) || rows(first) != 202 {
		t.Errorf("first page has %d rows (old fulfilled listed: %v), want 202", rows(first), listed(first, oldDone))
	}
	// Paging back reaches every order once: 453 to 254, 253 to 54, 53 to 1.
	if !strings.Contains(first, `href="/orders?before=254"`) {
		t.Error("no link to older orders")
	}
	second, third := page(owner, "/orders?before=254"), page(owner, "/orders?before=54")
	if rows(second) != 200 || !strings.Contains(second, `href="/orders?before=54"`) {
		t.Errorf("second page has %d rows", rows(second))
	}
	if rows(third) != 53 || !listed(third, oldDone) || !listed(third, oldOpen) || strings.Contains(third, "Older orders</a>") || !strings.Contains(third, "Newest orders</a>") {
		t.Errorf("last page has %d rows, want the first 53 orders and no older link", rows(third))
	}
	if body := page(owner, "/orders?before=1"); !strings.Contains(body, "No older orders") {
		t.Error("a page before the first order should say so")
	}
	// A link opens an old order, and only for its own business.
	link := fmt.Sprintf("/orders?id=%d", oldDone.ID)
	if body := page(owner, link); !listed(body, oldDone) || rows(body) != 203 {
		t.Error("a link to an old order should open it, once")
	}
	if body := page(owner, fmt.Sprintf("/orders?id=%d", oldOpen.ID)); rows(body) != 202 {
		t.Errorf("an order already on the page is repeated: %d rows", rows(body))
	}
	for _, path := range []string{"/orders", link, "/orders?before=54", "/orders?show=pickup"} {
		if strings.Contains(page(stranger, path), "Ana Waits") {
			t.Errorf("another business sees an order at %s", path)
		}
	}

	// Fulfilling it is confirmed, though it is old and no longer open.
	loc := do(owner, http.MethodPost, statusPath, url.Values{"status": {domain.OrderStatusFulfilled}}).Header().Get("Location")
	if body := page(owner, loc); !strings.Contains(body, oldOpen.Code()+" was marked fulfilled.") {
		t.Errorf("no confirmation at %q", loc)
	}
	if listed(page(owner, "/orders"), oldOpen) {
		t.Error("a fulfilled old order should leave the first page")
	}

	// Open pickups page the same way.
	exec(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, channel, subtotal, total)
		SELECT $1, 453 + g, $2, CURRENT_DATE, 'open', 'online_pickup', 5, 5 FROM generate_series(1, 205) g`, ws, ana.ID)
	pickups := page(owner, "/orders?show=pickup")
	if rows(pickups) != 200 || !strings.Contains(pickups, `href="/orders?before=459&amp;show=pickup"`) {
		t.Errorf("open pickups: %d rows, or no older link", rows(pickups))
	}
	if body := page(owner, "/orders?before=459&show=pickup"); rows(body) != 6 || !listed(body, oldPickup) {
		t.Errorf("older pickups: %d rows, want 6 with the old one", rows(body))
	}
}
