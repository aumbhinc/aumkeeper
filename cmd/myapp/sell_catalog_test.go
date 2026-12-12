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
	"aumkeeper/internal/repository"
)

// One button puts the priced catalog online; prices are typed in dollars.
func TestSellWholeCatalog(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_sell_catalog")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "catalog-owner@example.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	products := repository.NewProductRepository(repository.New(pool))
	add := func(name, status string, price float64) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: ws, Name: name, SKU: name, Price: price, Status: status}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	coffee := add("Coffee", "active", 12)
	add("Unpriced", "active", 0)
	add("Retired", "archived", 5)

	h := asAccount(owner, handlers.NewPublishingHandler(pool))
	do := func(method string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/online-store/products", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	online := func() (names string, cents int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(name, ',' ORDER BY id), ''), COALESCE(SUM((online_price*100)::bigint), 0)::bigint
			FROM products WHERE workspace_id=$1 AND online_published AND online_pickup`, ws).Scan(&names, &cents); err != nil {
			t.Fatal(err)
		}
		return
	}

	rec := do(http.MethodPost, url.Values{"action": {"all"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store/products?added=1" {
		t.Fatalf("sell all: status %d, %q", rec.Code, rec.Header().Get("Location"))
	}
	if names, cents := online(); names != "Coffee" || cents != 1200 {
		t.Fatalf("online %q at %d cents", names, cents)
	}
	rec = do(http.MethodPost, url.Values{"id": {itoa(coffee)}, "price": {"9.99"}, "published": {"on"}, "pickup": {"on"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save: status %d, %s", rec.Code, rec.Body)
	}
	if _, cents := online(); cents != 999 {
		t.Fatalf("price saved as %d cents", cents)
	}
	if body := do(http.MethodGet, nil).Body.String(); !strings.Contains(body, `value="9.99"`) {
		t.Fatalf("price should show in dollars: %s", body)
	}
}
