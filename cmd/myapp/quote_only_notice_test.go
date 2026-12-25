package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner who published a priced item, then saved a pickup address, had a
// shop that said "Order ahead for pickup" and an item nobody could order,
// and no page said so (#1664). "You're online" and "Online store" now do,
// until no item is left that the step on Choose products would offer.
func TestOwnerIsToldWhichItemsOnlyTakeQuotes(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("q", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_quote_only_notice")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	// goOnline signs a new owner up and publishes one priced item with the
	// form's choice left as an older form sends it: quote requests.
	goOnline := func(email, business, item string) (b *browser, ws int, productID string) {
		t.Helper()
		b = &browser{t: t, app: app, cookies: map[string]string{}}
		b.expect(http.MethodPost, "/auth/start", url.Values{"email": {email}}, "/auth/check-email", "", "")
		token := regexp.MustCompile(regexp.QuoteMeta(origin+"/auth/verify?token=") + `([^\s]+)`).FindStringSubmatch(mailer.sent[len(mailer.sent)-1].Body)
		if token == nil {
			t.Fatal("sign-in email has no link")
		}
		b.expect(http.MethodPost, "/auth/verify", url.Values{"token": {token[1]}}, "/onboarding", "", "")
		b.expect(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {business}}, handlers.GoOnlinePhotoPath, "", "")
		review := uploadPhoto(t, b, handlers.GoOnlinePhotoPath)
		u, err := url.Parse(review)
		if err != nil {
			t.Fatal(err)
		}
		productID = u.Query().Get("id")
		b.expect(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {productID}, "version": {formVersion(t, b.page(review))},
			"name": {item}, "price": {"12.50"}}, handlers.GoOnlineLivePath, "", "")
		if err := pool.QueryRow(ctx, `SELECT workspace_id FROM products WHERE id = $1`, productID).Scan(&ws); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE products SET stock_quantity = 5 WHERE id = $1`, productID)
		return b, ws, productID
	}
	const link = ` <a class="commerce-link" href="/online-store/products">Choose which ones they can order.</a>`
	// told checks both pages for the line; "" means neither may have one.
	told := func(b *browser, when, want string) {
		t.Helper()
		for _, path := range []string{handlers.GoOnlineLivePath, "/online-store"} {
			page := b.page(path)
			if want == "" {
				if strings.Contains(page, "quote requests. Customers can't order") || strings.Contains(page, "data-quote-only") {
					t.Errorf("%s: %s says items only take quotes", when, path)
				}
			} else if !strings.Contains(page, ">"+want+link) {
				t.Errorf("%s: %s lacks %q with its link", when, path, want)
			}
		}
	}

	const one = "1 item online only takes quote requests. Customers can't order it yet."
	owner, ws, scarf := goOnline("quotes@example.test", "Lotus Boutique", "Wool scarf")
	other, otherWS, _ := goOnline("quotes-other@example.test", "Other Boutique", "Foreign scarf")
	told(owner, "no pickup address", "") // the address is the first thing missing
	exec(`UPDATE storefronts SET pickup_address = '1 Main St' WHERE workspace_id = ANY($1::bigint[])`, []int64{int64(ws), int64(otherWS)})

	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if shop := shopper.page("/shop/lotus-boutique"); !strings.Contains(shop, "Order ahead for pickup") || !strings.Contains(shop, "Request a quote") {
		t.Error("the shop should say Order ahead while the item only takes quotes")
	}
	told(owner, "address saved", one)

	// Two of them, one without a price, which the step doesn't offer.
	add := func(name string, price float64, inquiry bool) (id string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_inquiry, online_price)
			VALUES ($1, $2, $2, $3, 5, 'active', true, $4, $3) RETURNING id::text`, ws, name, price, inquiry).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	dress := add("Linen dress", 28, true)
	add("Alterations", 0, true)
	told(owner, "two items", "2 items online only take quote requests. Customers can't order them yet.")

	// The step it links to makes the line go away; a look-alike the step
	// leaves out and an item customers only look at don't bring it back.
	owner.expect(http.MethodPost, "/online-store/products", url.Values{"action": {"take-orders"}, "pick": {scarf}}, "/online-store/products", "ordering", "1")
	told(owner, "one of two switched", one)
	owner.expect(http.MethodPost, "/online-store/products", url.Values{"action": {"take-orders"}, "pick": {dress}}, "/online-store/products", "ordering", "1")
	told(owner, "all switched", "")
	add("Marlboro Red", 9, true)
	add("Display vase", 40, false)
	told(owner, "only a look-alike and a show-only item", "")
	told(other, "another business", one) // its own item, still

	// A store that can't take orders isn't told customers could order.
	exec(`UPDATE storefronts SET enabled = FALSE WHERE workspace_id = $1`, otherWS)
	if strings.Contains(other.page("/online-store"), "data-quote-only") {
		t.Error("a private store says its items only take quotes")
	}

	// The count goes past the 100 the step lists at a time.
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_inquiry, online_price)
		SELECT $1, 'BULK-' || n, 'Candle ' || n, 5, 5, 'active', true, true, 5 FROM generate_series(1, 120) n`, ws)
	if n, err := repository.CountPricedQuoteItems(ctx, pool, ws); err != nil || n != 120 {
		t.Errorf("counted %d (%v), want 120", n, err)
	}
}
