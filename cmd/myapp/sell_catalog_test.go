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

	// An ordinary catalog is asked for the tick too: the look recognizing
	// nothing doesn't prove there is nothing to recognize (#1639).
	confirm := httptest.NewRecorder()
	h.ServeHTTP(confirm, httptest.NewRequest(http.MethodGet, "/online-store/products?confirm=all", nil))
	if body := confirm.Body.String(); !strings.Contains(body, "We found nothing here that looks like tobacco, vapor or alcohol.") || !strings.Contains(body, `name="checked" value="yes" required`) {
		t.Fatal("the confirmation should say the look found nothing, and still ask for the tick")
	}
	seen := seenOn(t, confirm.Body.String())
	rec := do(http.MethodPost, url.Values{"action": {"all"}, "confirm": {"yes"}, "seen": {seen}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store/products?confirm=all&tick=1#age-check" {
		t.Fatalf("sell all without the tick: status %d, %q", rec.Code, rec.Header().Get("Location"))
	}
	if names, _ := online(); names != "" {
		t.Fatalf("online without the tick: %q", names)
	}
	rec = do(http.MethodPost, url.Values{"action": {"all"}, "confirm": {"yes"}, "seen": {seen}, "checked": {"yes"}})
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

// The page lists what to fix before selling, counts same-name products only
// inside the workspace, and can show just the products not yet online.
func TestPublishingReviewsCatalogIssues(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_catalog_review")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "review-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "review-other@example.test")
	other.Role = domain.RoleOwner
	products := repository.NewProductRepository(repository.New(pool))
	add := func(a domain.Account, name, sku string, price float64) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: sku, Price: price, Status: "active"}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	add(owner, "Mug", "MUG", 8)
	add(owner, "mug ", "MUG2", 8)
	add(owner, "Unpriced", "UNP", 0)
	add(other, "Elsewhere", "ONLY", 0) // a same name in another workspace must not count
	add(other, "Unique elsewhere", "MUG", 5)
	add(other, "Live", "LIVE", 5)
	published := add(owner, "Live", "LIVE", 3)
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published=true, online_pickup=true WHERE id=$1`, published); err != nil {
		t.Fatal(err)
	}

	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(owner, handlers.NewPublishingHandler(pool)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	body := get("/online-store/products")
	for _, want := range []string{"Review before you sell", "No online price", `href="#price-`, "1 other product share this name", "Rename it"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "Elsewhere") {
		t.Error("another workspace's products leaked into the page")
	}
	waiting := get("/online-store/products?show=waiting")
	if strings.Contains(waiting, ">Live<") || !strings.Contains(waiting, ">Mug<") {
		t.Errorf("show=waiting must list only products not yet online")
	}
}
