package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// What people read about an imported product nobody has counted (#1650): the
// owner is told to count it, the store doesn't call it sold out and still
// takes no order for it, and setting it to 0 makes it sold out.
func TestNeverCountedProductPages(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "never_counted")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	accounts := repository.NewAccountRepository(repository.New(pool))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	signIn := func(userID int, tok string) shopClient {
		t.Helper()
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return shopClient{t: t, app: app, token: tok}
	}
	acct, rivalAcct := newAccount(t, ctx, pool, "owner@blank.example"), newAccount(t, ctx, pool, "rival@blank.example")
	ws := acct.Workspace.ID
	owner, rival := signIn(acct.User.ID, strings.Repeat("o", 43)), signIn(rivalAcct.User.ID, strings.Repeat("r", 43))
	clerk, err := accounts.UpsertUser(ctx, "clerk@blank.example")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, clerk.ID)
	member := signIn(clerk.ID, strings.Repeat("m", 43))

	var mug int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, unit, price, stock_quantity, reorder_level, status,
			online_published, online_price, online_pickup)
		VALUES ($1, 'MUG', 'Imported mug', 'each', 5, 0, 4, 'active', true, 5, true) RETURNING id`, ws).Scan(&mug); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Box of 6', 6, 25)`, ws, mug)
	exec(`INSERT INTO storefronts (workspace_id, slug, display_name, enabled, pickup_address) VALUES ($1, 'blank-shop', 'Blank Shop', true, '1 Main St')`, ws)
	product := fmt.Sprintf("/products/%d", mug)
	shop := &browser{t: t, app: app, cookies: map[string]string{}}
	public := func(path string) string {
		t.Helper()
		rec := shop.do(http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	check := func(what, body string, want, not []string) {
		t.Helper()
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s lacks %q", what, s)
			}
		}
		for _, s := range not {
			if strings.Contains(body, s) {
				t.Errorf("%s has %q", what, s)
			}
		}
	}
	const count = `<a href="/products/counts">Count stock</a>`

	check("the products page", owner.page("/products"),
		[]string{`<span class="stock">Not counted yet</span>`, `Not counted<span class="n">1</span>`, `Restock<span class="n">0</span>`, `id="uncounted-note"`, count},
		[]string{`<span class="stock out">`, `class="chip-alert"`})
	check("a member's products page", member.page("/products"), []string{"Not counted yet", "Ask an owner or admin"}, []string{`href="/products/counts"`})
	check("the product page", owner.page(product), []string{"<b>Not counted yet</b>", count, `<span class="muted">Not counted yet</span>`},
		[]string{"Out of stock", "0 in stock", `<b class="num">0</b> each on hand`, "0 × Box of 6"})
	check("a member's product page", member.page(product), []string{"<b>Not counted yet</b>", "Enter the count below"}, []string{`href="/products/counts"`})
	check("the dashboard", owner.page("/dashboard"), []string{"1 product not counted yet", "/products?show=uncounted"}, []string{"to restock"})
	check("the executive report", owner.page("/executive"), []string{"1 not counted yet, so not judged here"}, nil)
	check("purchasing", owner.page("/purchasing"), []string{"1 not counted yet, so not listed here"}, []string{"Imported mug</span>", `name="pick"`})

	stores := []string{"/shop/blank-shop", fmt.Sprintf("/shop/blank-shop/p/%d", mug)}
	for _, path := range stores {
		check(path, public(path), []string{"Imported mug", "Not available online yet"}, []string{"Sold out", ">Available<", fmt.Sprintf(`name="qty_%d"`, mug)})
	}
	if rec := shop.do(http.MethodPost, "/shop/blank-shop/cart", url.Values{fmt.Sprintf("qty_%d", mug): {"1"}}); rec.Code != http.StatusConflict {
		t.Errorf("the cart took a product nobody has counted: %d", rec.Code)
	}

	t.Setenv("PICKUP_REQUEST_WORKSPACE_ID", fmt.Sprint(ws))
	for _, path := range stores {
		check(path, public(path), []string{"Store confirmation required", fmt.Sprintf(`name="qty_%d"`, mug)}, []string{"Sold out", ">Available<"})
	}
	if rec := shop.do(http.MethodPost, stores[0]+"/cart", url.Values{fmt.Sprintf("qty_%d", mug): {"2"}}); rec.Code >= 400 {
		t.Fatalf("cart: %d", rec.Code)
	}
	checkout := stores[0] + "/cart/checkout"
	page := public(checkout)
	check("request", page, []string{"Request pickup", "Wait for confirmation"}, []string{"Place pickup order"})
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page)
	if quote == nil {
		t.Fatal("missing quote")
	}
	response := shop.do(http.MethodPost, checkout, url.Values{"quote": {quote[1]}, "name": {"Alex"}, "email": {"alex@example.test"}, "phone": {"318-555-0100"}})
	check("received", response.Body.String(), []string{"Pickup request #", "Wait for the store"}, nil)
	var requests, moves int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM service_inquiries WHERE workspace_id=$1 AND message LIKE '%2 × #%Imported mug%'), (SELECT count(*) FROM stock_movements WHERE product_id=$2)`, ws, mug).Scan(&requests, &moves); err != nil || requests != 1 || moves != 0 {
		t.Fatalf("requests=%d moves=%d err=%v", requests, moves, err)
	}

	// Another business sees none of it and cannot set it.
	check("another business's products page", rival.page("/products"), nil, []string{"Imported mug", `Not counted<span`})
	if rec := rival.do(http.MethodGet, product, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business opens the product: %d", rec.Code)
	}
	zero := func() url.Values {
		return url.Values{"reason": {"counted"}, "quantity": {"0"}, "receiptKey": {strings.Repeat("z", 20)}}
	}
	if rec := rival.do(http.MethodPost, product+"/stock", zero()); rec.Code == http.StatusSeeOther {
		t.Error("another business set the stock")
	}
	check("the product page after that", owner.page(product), []string{"<b>Not counted yet</b>"}, nil)

	// The owner says there are none: from now on 0 is 0.
	if rec := owner.do(http.MethodPost, product+"/stock", zero()); rec.Code != http.StatusSeeOther {
		t.Fatalf("set to 0: %d", rec.Code)
	}
	check("the products page after", owner.page("/products"), []string{`<span class="stock out">Out of stock</span>`, `Restock<span class="n">1</span>`},
		[]string{`Not counted<span`, `>Not counted yet<`, `id="uncounted-note"`})
	check("the product page after", owner.page(product), []string{"Out of stock"}, []string{"Not counted yet"})
	check("the dashboard after", owner.page("/dashboard"), []string{"1 product to restock"}, []string{"not counted yet"})
	for _, path := range stores {
		check(path+" after", public(path), []string{"Sold out"}, []string{"Not available online yet"})
	}
}

// A 0 typed on Add product is a count; a box left empty is not (#1650).
func TestAddProductZeroTypedOrLeftEmpty(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "add_product_zero")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@zero.example")
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(strings.Repeat("o", 43)), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	shop := shopClient{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true), token: strings.Repeat("o", 43)}
	for _, c := range []struct {
		sku, typed string
		notCounted bool
	}{{"EMPTY", "", true}, {"BLANKS", "  ", true}, {"ZERO", "0", false}, {"FIVE", "5", false}} {
		if rec := shop.do(http.MethodPost, "/addproduct", url.Values{"name": {c.sku}, "sku": {c.sku}, "price": {"5"}, "status": {"active"}, "stockQuantity": {c.typed}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("add %s: %d", c.sku, rec.Code)
		}
		products, err := repository.NewProductRepository(repository.New(pool)).List(ctx, owner.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, p := range products {
			if p.SKU == c.sku {
				found = true
				if p.NotCounted != c.notCounted {
					t.Errorf("%s, typed %q: not counted = %v, want %v", c.sku, c.typed, p.NotCounted, c.notCounted)
				}
			}
		}
		if !found {
			t.Errorf("%s was not added", c.sku)
		}
	}
	var note, by string
	if err := pool.QueryRow(ctx, `SELECT note, posted_email FROM stock_counts WHERE workspace_id = $1`, owner.Workspace.ID).Scan(&note, &by); err != nil || note != "Added with 0 in stock" || by != "owner@zero.example" {
		t.Errorf("the count says %q by %q (%v)", note, by, err)
	}
}
