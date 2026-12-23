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

// Checkout and order history share the receipt's address. The sale bell must
// ring on the view checkout leads to, once, and on no other (#1192 WP05).
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestSaleBellOnlyFollowsCheckout(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_sale_signal")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	h := handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false),
		services.NewOrderService(repository.NewOrderRepository(repos), nil),
		services.NewCustomerService(repository.NewCustomerRepository(repos)), products, nil)

	owner := newAccount(t, ctx, pool, "bell-owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "bell-other@example.com")
	other.Role = domain.RoleOwner
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: owner.Workspace.ID, SKU: "RICE", Name: "Rice", Price: 5, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}

	send := func(acct domain.Account, session, method, target string, form url.Values, signals []*http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: session})
		for _, c := range signals {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	sell := func(token string) (string, []*http.Cookie) {
		t.Helper()
		rec := send(owner, "till-one", http.MethodPost, "/addorder", url.Values{
			"token": {token}, "customer": {"walkin"}, "action": {"charge"},
			"product": {itoa(rice.ID)}, "quantity": {"1"}, "discount": {""},
			"payMethod": {"cash"}, "payAmount": {"5.00"}, "payRef": {""},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("sale: %d %s", rec.Code, rec.Body.String())
		}
		return rec.Header().Get("Location"), rec.Result().Cookies()
	}
	rings := func(rec *httptest.ResponseRecorder) bool {
		return strings.Contains(rec.Body.String(), `id="sale-bell"`)
	}

	first, signal := sell("bell-1")
	second, _ := sell("bell-2")
	if len(signal) != 1 {
		t.Fatalf("checkout set %d cookies, want the sale signal", len(signal))
	}

	// History on another sign-in, moments after the sale.
	if rec := send(owner, "till-two", http.MethodGet, first, nil, nil); rec.Code != http.StatusOK || rings(rec) {
		t.Fatalf("history on a second session: %d, rang %v", rec.Code, rings(rec))
	}
	if rings(send(owner, "till-two", http.MethodGet, first, nil, signal)) {
		t.Error("another session used the sale's signal")
	}
	if rec := send(other, "till-one", http.MethodGet, first, nil, signal); rec.Code != http.StatusNotFound || rings(rec) {
		t.Errorf("another workspace: %d", rec.Code)
	}
	if rings(send(owner, "till-one", http.MethodGet, second, nil, signal)) {
		t.Error("the signal rang for another order")
	}

	rec := send(owner, "till-one", http.MethodGet, first, nil, signal)
	if !rings(rec) {
		t.Fatal("the checkout's own receipt did not ring")
	}
	// The browser drops the cookie the response clears; history then is quiet.
	var cleared bool
	for _, c := range rec.Result().Cookies() {
		cleared = cleared || (c.Name == signal[0].Name && c.Path == first && c.MaxAge < 0)
	}
	if !cleared {
		t.Fatal("the signal was not used up")
	}
	if rings(send(owner, "till-one", http.MethodGet, first, nil, nil)) {
		t.Error("View receipt rang again")
	}

	// A repeated submit is not a new sale.
	again, repeat := sell("bell-1")
	if len(repeat) != 0 || rings(send(owner, "till-one", http.MethodGet, again, nil, repeat)) {
		t.Errorf("repeat submit signalled: %s", again)
	}
}
