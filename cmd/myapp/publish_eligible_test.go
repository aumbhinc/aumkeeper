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

// An owner publishes an imported catalog in one confirmed step, or one
// category at a time (#1639). The page says how many are online, ready and
// left out, and why. Prices, stock and barcodes stay as imported.
func TestPublishEligibleProducts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_publish_eligible")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "eligible-owner@example.test")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "eligible-other@example.test")
	other.Role = domain.RoleOwner
	products := repository.NewProductRepository(repository.New(pool))
	add := func(a domain.Account, name, category, status string, price float64, stock int) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: name, Barcodes: []string{"BC-" + strings.ReplaceAll(name, " ", "")},
			Category: category, Price: price, StockQuantity: stock, Status: status}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	add(owner, "Potato chips", "Snacks", "active", 2.49, 12)
	add(owner, "Trail mix", "Snacks", "active", 3.99, 0)
	add(owner, "Motor oil", "", "active", 8, 5)
	add(owner, "Dish soap", "Household & more", "active", 4, 3)
	add(owner, "Unpriced candy", "Snacks", "active", 0, 9)
	add(owner, "Marlboro Red", "Snacks", "active", 9, 20)
	aged := add(owner, "House cigar", "Counter", "active", 9, 20)
	add(owner, "Half written", "Snacks", "draft", 5, 1)
	add(owner, "Gone", "Snacks", "archived", 5, 1)
	add(other, "Their chips", "Snacks", "active", 1, 1)
	if _, err := pool.Exec(ctx, `UPDATE products SET min_age=21 WHERE id=$1`, aged); err != nil {
		t.Fatal(err)
	}

	const list = "/online-store/products"
	do := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := httptest.NewRecorder()
		asAccount(owner, handlers.NewPublishingHandler(pool)).ServeHTTP(rec, req)
		return rec
	}
	has := func(what, body string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing %q", what, w)
			}
		}
	}
	online := func() string {
		t.Helper()
		var names string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(name, ',' ORDER BY id), '') FROM products WHERE online_published AND online_pickup`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	// Everything publishing must leave alone, for both businesses.
	records := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT string_agg(concat_ws('|', p.id, p.sku, p.name, p.price, p.cost, p.stock_quantity, p.status, p.min_age,
			(SELECT string_agg(c.kind || ':' || c.code, '+' ORDER BY c.kind, c.code) FROM product_codes c WHERE c.product_id=p.id)), E'\n' ORDER BY p.id) FROM products p`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := records()
	if !strings.Contains(before, "BC-") {
		t.Fatal("the barcodes are not in the comparison")
	}

	has("list", do(http.MethodGet, list, nil).Body.String(),
		"<strong>0</strong> online", "<strong>4</strong> ready to publish (1 with no stock)", "<strong>1</strong> left out: no price",
		"<strong>1</strong> left out: age limit", "<strong>1</strong> left out: may need an age limit", "<strong>1</strong> not active",
		"Publish all eligible products", `<option value="">No category (1)</option>`, `<option value="Snacks">Snacks (2)</option>`)

	// Without a confirmation nothing changes: the owner sees the numbers.
	rec := do(http.MethodPost, list, url.Values{"action": {"all"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?confirm=all" || online() != "" {
		t.Fatalf("unconfirmed publish: %d %q, online %q", rec.Code, loc, online())
	}
	rec = do(http.MethodPost, list, url.Values{"action": {"category"}, "category": {"Household & more"}})
	if loc := rec.Header().Get("Location"); loc != list+"?category=Household+%26+more&confirm=category" || online() != "" {
		t.Fatalf("unconfirmed category: %q, online %q", loc, online())
	}
	has("confirm all", do(http.MethodGet, list+"?confirm=all", nil).Body.String(),
		"Publish 4 products?", "1 of these has no stock.", "Yes, publish 4", `name="confirm" value="yes"`, "left out: no price",
		"Some of your products have an age limit or look like tobacco, vapor or alcohol.", `name="checked" value="yes" required`, "None of the 4 needs an age limit.")
	has("confirm category", do(http.MethodGet, list+"?confirm=category&category=Snacks", nil).Body.String(),
		"Publish 2 products?", "Category: Snacks", `name="category" value="Snacks"`)
	if body := do(http.MethodGet, list+"?confirm=category&category=Nowhere", nil).Body.String(); !strings.Contains(body, "Nothing to publish") || strings.Contains(body, "Yes, publish") {
		t.Error("an unknown category should offer nothing to publish")
	}

	// This catalog has a look-alike and an age limit, and the look misses
	// brands it doesn't know. So a bulk step also needs the owner's tick
	// that they looked. Without it nothing changes.
	rec = do(http.MethodPost, list, url.Values{"action": {"all"}, "confirm": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?confirm=all&tick=1#age-check" || online() != "" {
		t.Fatalf("publish without the tick: %d %q, online %q", rec.Code, loc, online())
	}
	rec = do(http.MethodPost, list, url.Values{"action": {"category"}, "category": {"Snacks"}, "confirm": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?category=Snacks&confirm=category&tick=1#age-check" || online() != "" {
		t.Fatalf("category without the tick: %d %q, online %q", rec.Code, loc, online())
	}
	has("unticked", do(http.MethodGet, list+"?confirm=all&tick=1", nil).Body.String(), "Tick the box to say you've looked. Nothing was published.")

	// One category, then the products without one, then the rest.
	for _, step := range []struct {
		form     url.Values
		loc, now string
	}{
		{url.Values{"action": {"category"}, "category": {"Snacks"}, "confirm": {"yes"}, "checked": {"yes"}}, "?added=2&left=1", "Potato chips,Trail mix"},
		{url.Values{"action": {"category"}, "category": {""}, "confirm": {"yes"}, "checked": {"yes"}}, "?added=1", "Potato chips,Trail mix,Motor oil"},
		{url.Values{"action": {"all"}, "confirm": {"yes"}, "checked": {"yes"}}, "?added=1&left=1", "Potato chips,Trail mix,Motor oil,Dish soap"},
		{url.Values{"action": {"all"}, "confirm": {"yes"}, "checked": {"yes"}}, "?added=0&left=1", "Potato chips,Trail mix,Motor oil,Dish soap"},
	} {
		rec := do(http.MethodPost, list, step.form)
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+step.loc || online() != step.now {
			t.Fatalf("%v: %d %q, online %q", step.form, rec.Code, loc, online())
		}
	}
	if after := records(); after != before {
		t.Errorf("publishing changed the records:\n%s\nwas\n%s", after, before)
	}
	after := do(http.MethodGet, list, nil).Body.String()
	has("after", after, "<strong>4</strong> online", "<strong>0</strong> ready to publish")
	if strings.Contains(after, "Publish all eligible products") {
		t.Error("nothing is ready, but the button is still there")
	}
}
