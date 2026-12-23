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

// #1192 (Operation Jared): an owner who signed up and added products taps
// Go Online once. The store gets a unique web address from the business
// name, the products are shown (an unpriced, out-of-stock service as a quote
// item, #1192 WP06), and every product has its own public link. Nothing can
// be ordered without a price and a pickup address, and another business's
// products never show.
func TestGoOnlineShowcaseAndProductLinks(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_go_online")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner := newAccount(t, ctx, pool, "glass-owner@example.test")
	owner.Role = domain.RoleOwner
	twin := newAccount(t, ctx, pool, "glass-twin@example.test")
	twin.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	exec(`UPDATE workspaces SET name='Harbor Glass' WHERE id = ANY($1::bigint[])`, []int64{int64(owner.Workspace.ID), int64(twin.Workspace.ID)})

	product := func(ws int, name string, price float64) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, status)
			VALUES ($1, $2, $2, '', 'each', $3, 0, 5, 'active') RETURNING id`, ws, name, price).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	priced := product(owner.Workspace.ID, "Shower door", 450)
	quote := product(owner.Workspace.ID, "Custom mirror", 0)
	exec(`UPDATE products SET stock_quantity=0 WHERE id=$1`, quote)
	foreign := product(twin.Workspace.ID, "Twin item", 10)
	var archived int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, unit, price, cost, stock_quantity, status)
		VALUES ($1, 'OLD', 'Old item', '', 'each', 5, 0, 5, 'archived') RETURNING id`, owner.Workspace.ID).Scan(&archived); err != nil {
		t.Fatal(err)
	}

	settings := handlers.NewMerchantStoreHandler(pool, "", true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	post := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/online-store", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		asAccount(acct, settings).ServeHTTP(rec, req)
		return rec
	}
	publicGet := func(target string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Host = "aumkeeper.test"
		public.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	goOnline := url.Values{"action": {"go-online"}}

	// Before: one button, named for the business; no address to type.
	rec := httptest.NewRecorder()
	asAccount(owner, settings).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store", nil))
	if page := rec.Body.String(); !strings.Contains(page, `value="go-online"`) || !strings.Contains(page, "Put my store live") || !strings.Contains(page, "puts Harbor Glass online") || !strings.Contains(page, ">Go online</button>") {
		t.Fatal("new store page should offer Go online for the business")
	}
	if code := post(member, goOnline).Code; code != http.StatusForbidden {
		t.Fatalf("member go online: %d", code)
	}

	if loc := post(owner, goOnline).Header().Get("Location"); loc != "/online-store?saved=online#store-state" {
		t.Fatalf("go online redirect %q", loc)
	}
	s, err := repository.OwnerStorefront(ctx, pool, owner.Workspace.ID)
	if err != nil || s.Slug != "harbor-glass" || !s.Enabled || s.DisplayName != "Harbor Glass" {
		t.Fatalf("store %+v (%v)", s, err)
	}
	// A second business with the same name gets the next free address.
	post(twin, goOnline)
	if t2, err := repository.OwnerStorefront(ctx, pool, twin.Workspace.ID); err != nil || t2.Slug != "harbor-glass-2" || !t2.Enabled {
		t.Fatalf("twin store %+v (%v)", t2, err)
	}

	// Signed out: the store shows both products, the unpriced one as a
	// quote item, and never the archived or the other business's.
	code, body := publicGet("/shop/harbor-glass")
	if code != http.StatusOK || !strings.Contains(body, "Shower door") || !strings.Contains(body, "Custom mirror") ||
		!strings.Contains(body, "Price on request") || !strings.Contains(body, "/shop/harbor-glass/ask?product="+strconv.Itoa(quote)) {
		t.Fatalf("showcase: %d", code)
	}
	if code, _ := publicGet("/shop/harbor-glass/ask?product=" + strconv.Itoa(quote)); code != http.StatusOK {
		t.Fatalf("quote form for the unpriced item: %d", code)
	}
	if strings.Contains(body, "Old item") || strings.Contains(body, "Twin item") {
		t.Fatal("showcase leaked an archived or foreign product")
	}
	if strings.Contains(body, `name="qty_`) {
		t.Fatal("a store with no pickup address must not take orders")
	}
	if !strings.Contains(body, "/shop/harbor-glass/p/"+strconv.Itoa(priced)) {
		t.Fatal("catalog should link each product's page")
	}

	// Product pages: 200 for this store's shown products, 404 otherwise.
	if code, body := publicGet("/shop/harbor-glass/p/" + strconv.Itoa(priced)); code != http.StatusOK || !strings.Contains(body, "$450.00") || !strings.Contains(body, `property="og:title"`) {
		t.Fatalf("priced product page: %d", code)
	}
	if code, body := publicGet("/shop/harbor-glass/p/" + strconv.Itoa(quote)); code != http.StatusOK || !strings.Contains(body, "Price on request") ||
		!strings.Contains(body, "Request a quote") || strings.Contains(body, "Add to cart") || strings.Contains(body, "Sold out") {
		t.Fatalf("unpriced product page: %d", code)
	}
	for _, p := range []int{archived, foreign, 999999} {
		if code, _ := publicGet("/shop/harbor-glass/p/" + strconv.Itoa(p)); code != http.StatusNotFound {
			t.Errorf("product %d on the wrong store: %d", p, code)
		}
	}
	// An unpriced item can never reach a cart, even by a hand-made post.
	cart := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/shop/harbor-glass/cart", strings.NewReader("qty_"+strconv.Itoa(quote)+"=1"))
	req.Host = "aumkeeper.test"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	public.ServeHTTP(cart, req)
	var lines int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE workspace_id=$1`, owner.Workspace.ID).Scan(&lines); err != nil || lines != 0 {
		t.Fatalf("orders after posting an unpriced item: %d (%v)", lines, err)
	}
	if strings.Contains(cart.Body.String(), "$0.00") && strings.Contains(cart.Body.String(), "Custom mirror") {
		t.Fatal("an unpriced item was priced at $0.00 in the cart")
	}

	// After: the owner sees the link, share buttons and a Later to-do.
	rec = httptest.NewRecorder()
	asAccount(owner, settings).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/online-store?saved=online", nil))
	page := rec.Body.String()
	// The address an owner reads and copies is a full link, not a bare path (#1272).
	for _, want := range []string{"Share your link below", ">example.com/shop/harbor-glass<", "Share your store", "/shop/harbor-glass/p/" + strconv.Itoa(priced), "Later to-do", "Public pickup address"} {
		if !strings.Contains(page, want) {
			t.Errorf("online store page missing %q", want)
		}
	}

	// Going online again keeps the address and what the owner chose.
	exec(`UPDATE products SET online_published=FALSE WHERE id=$1`, quote)
	post(owner, url.Values{"action": {"unpublish"}})
	post(owner, goOnline)
	var quoteOnline bool
	pool.QueryRow(ctx, `SELECT online_published FROM products WHERE id=$1`, quote).Scan(&quoteOnline)
	if s, _ := repository.OwnerStorefront(ctx, pool, owner.Workspace.ID); s.Slug != "harbor-glass" || !s.Enabled || quoteOnline {
		t.Fatalf("second go online changed the store or the owner's choice: %+v quote=%v", s, quoteOnline)
	}
	// Unpublishing a product takes its link down.
	if code, _ := publicGet("/shop/harbor-glass/p/" + strconv.Itoa(quote)); code != http.StatusNotFound {
		t.Fatalf("unpublished product link: %d", code)
	}

	// A renamed shop still owns its old address. The base is occupied and
	// the second candidate is retired, so a third shop must get the third.
	exec(`UPDATE storefronts SET slug='renamed-shop' WHERE workspace_id=$1`, twin.Workspace.ID)
	third := newAccount(t, ctx, pool, "glass-third@example.test")
	exec(`UPDATE workspaces SET name='Harbor Glass' WHERE id=$1`, third.Workspace.ID)
	product(third.Workspace.ID, "Window", 0)
	result, err := repository.GoOnline(ctx, pool, third.Workspace.ID)
	if err != nil || result.Slug != "harbor-glass-3" || result.ProductsShown != 1 {
		t.Fatalf("retired address retry: %+v (%v)", result, err)
	}
	var claimant int
	if err := pool.QueryRow(ctx, `SELECT workspace_id FROM storefront_slug_claims WHERE slug='harbor-glass-2'`).Scan(&claimant); err != nil || claimant != twin.Workspace.ID {
		t.Fatalf("retired address claimant: %d (%v)", claimant, err)
	}
	if code, _ := publicGet("/shop/harbor-glass-2"); code != http.StatusNotFound {
		t.Fatalf("retired address served: %d", code)
	}
}
