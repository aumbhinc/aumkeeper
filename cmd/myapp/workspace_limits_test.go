package main

import (
	"context"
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

// Two businesses, one person's ids posted into the other's checkout (#547).
func TestOrderIgnoresForeignCustomerAndProduct(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_foreign_ids")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false), orders, customers, products, nil)

	a := newAccount(t, ctx, pool, "a@example.com")
	b := newAccount(t, ctx, pool, "b@example.com")
	cust, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: a.Workspace.ID, Company: "Acme Secret"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: a.Workspace.ID, SKU: "RICE", Name: "Rice", Price: 12.99, StockQuantity: 5})
	if err != nil {
		t.Fatal(err)
	}

	post := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/addorder", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	for name, form := range map[string]url.Values{
		"foreign customer and product": {"customer": {itoa(cust.ID)}, "orderDate": {"2026-12-06"}, "product": {itoa(rice.ID), ""}, "quantity": {"2", ""}},
		"foreign product only":         {"orderDate": {"2026-12-06"}, "product": {itoa(rice.ID), ""}, "quantity": {"2", ""}},
	} {
		rec := post(b, form)
		if rec.Code == http.StatusSeeOther {
			t.Errorf("%s: B placed an order from A's records (%s)", name, rec.Header().Get("Location"))
		}
		if strings.Contains(rec.Body.String(), "Acme Secret") {
			t.Errorf("%s: response leaks A's customer", name)
		}
	}
	if list, _ := orders.ListOrders(ctx, b.Workspace.ID); len(list) != 0 {
		t.Errorf("B has %d orders, want 0", len(list))
	}
	if list, _ := orders.ListOrders(ctx, a.Workspace.ID); len(list) != 0 {
		t.Errorf("A has %d orders, want 0", len(list))
	}
	if list, _ := products.ListProducts(ctx, a.Workspace.ID); list[0].StockQuantity != 5 {
		t.Errorf("A's stock changed to %d", list[0].StockQuantity)
	}

	// The checkout draft in the browser is keyed by business and person, so a
	// shared device never opens one account's cart for another.
	// The checkout form only shows once the business has a product.
	if _, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: b.Workspace.ID, SKU: "TEA", Name: "Tea", Price: 3, StockQuantity: 1}); err != nil {
		t.Fatal(err)
	}
	scope := func(acct domain.Account) string {
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addorder", nil))
		body := rec.Body.String()
		i := strings.Index(body, `data-scope="`)
		if i < 0 {
			t.Fatalf("no draft scope: %d %.300s", rec.Code, body)
		}
		return strings.SplitN(body[i+len(`data-scope="`):], `"`, 2)[0]
	}
	sa, sb := scope(a), scope(b)
	want := "w" + itoa(a.Workspace.ID) + "u" + itoa(a.User.ID)
	if sa != want || sb == "" || sa == sb {
		t.Errorf("draft scopes: a=%q (want %q) b=%q", sa, want, sb)
	}
}
