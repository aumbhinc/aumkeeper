package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// TestGoldenPathSignupToFirstSale is the Phase 1 golden path (#537): a
// brand-new business, with no seeded data, signs up from the emailed link,
// sets its time zone, adds a product, rings up a counter sale, opens its
// pickup store, takes an online pickup order and accepts it. Every step goes
// through the real routes, the way a browser would send it, with no
// repository shortcuts. Posts carry Origin but not Sec-Fetch-Site, like
// browsers without Fetch Metadata (the #144 failure). It runs in CI on every
// merge and logs how long each step and the whole path take.
func TestGoldenPathSignupToFirstSale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("g", 32))
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_golden_path")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	owner := &browser{t: t, app: app, cookies: map[string]string{}}
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}

	started := time.Now()
	last := started
	var timings []string
	step := func(name string) {
		now := time.Now()
		timings = append(timings, fmt.Sprintf("%s %s", name, now.Sub(last).Round(time.Millisecond)))
		last = now
	}
	redirect := func(name string, method, path string, form url.Values, want string) string {
		t.Helper()
		rec := owner.do(method, path, form)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, want) {
			t.Fatalf("%s: status %d, redirect %q, want 303 to %q\n%s", name, rec.Code, loc, want, rec.Body)
		}
		return loc
	}
	page := func(name string, b *browser, path string, want ...string) string {
		t.Helper()
		rec := b.do(http.MethodGet, path, nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: GET %s status %d", name, path, rec.Code)
		}
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Fatalf("%s: GET %s missing %q", name, path, text)
			}
		}
		return body
	}

	// 1. Sign up from the home page and confirm the emailed link.
	const email = "golden-owner@example.test"
	page("signed-out home", owner, "/", "/auth/start")
	redirect("request link", http.MethodPost, "/auth/start", url.Values{"email": {email}}, "/auth/check-email")
	if len(mailer.sent) == 0 || mailer.sent[len(mailer.sent)-1].To != email {
		t.Fatal("no sign-in email was sent to the new owner")
	}
	token := regexp.MustCompile(regexp.QuoteMeta(origin+"/auth/verify?token=") + `([^\s]+)`).FindStringSubmatch(mailer.sent[len(mailer.sent)-1].Body)
	if token == nil {
		t.Fatal("sign-in email has no verification link")
	}
	page("open link", owner, "/auth/verify?token="+token[1])
	redirect("confirm email", http.MethodPost, "/auth/verify", url.Values{"token": {token[1]}}, "/onboarding")
	if owner.cookies[handlers.SessionCookie] == "" {
		t.Fatal("confirming the link did not start a session")
	}
	step("sign-up")

	// 2. Set up the workspace with its time zone.
	page("workspace setup", owner, "/onboarding", `name="timeZone"`)
	redirect("create workspace", http.MethodPost, "/onboarding", url.Values{
		"fullName": {"Gale Owner"}, "businessName": {"Golden Path Goods"}, "state": {"Arizona"}, "timeZone": {"America/Phoenix"},
	}, "/dashboard?welcome=1")
	var zone string
	if err := pool.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE name = 'Golden Path Goods'`).Scan(&zone); err != nil || zone != "America/Phoenix" {
		t.Fatalf("workspace time zone = %q (error %v), want America/Phoenix", zone, err)
	}
	step("workspace and time zone")

	// 3. Add a product with stock and a price, straight from the sale screen.
	salePath := redirect("add product", http.MethodPost, "/addproduct?next=order", url.Values{
		"name": {"Breakfast Tea"}, "sku": {"GOLD-TEA"}, "price": {"10.00"}, "cost": {"4.00"}, "stockQuantity": {"5"},
	}, "/addorder?product=")
	step("first product")

	// 4. Ring up a cash sale at the counter.
	if rec := owner.do(http.MethodPost, "/addorder/tax", url.Values{"rate": {"8.25"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("set sales tax: status %d", rec.Code)
	}
	pos := page("new sale", owner, salePath, "Breakfast Tea")
	tile := regexp.MustCompile(`class="tile" data-id="([0-9]+)"[^>]*data-name="Breakfast Tea"`).FindStringSubmatch(pos)
	saleToken := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(pos)
	if tile == nil || saleToken == nil {
		t.Fatal("sale page did not provide the product and submission token")
	}
	product := tile[1]
	receipt := redirect("counter sale", http.MethodPost, "/addorder", url.Values{
		"token": {saleToken[1]}, "customer": {"walkin"}, "action": {"charge"}, "product": {product}, "quantity": {"1"},
		"payMethod": {"cash"}, "payAmount": {"10.83"}, "tendered": {"11.00"},
	}, "/orders/")
	page("receipt", owner, receipt, "Sale complete", "Breakfast Tea", "$10.83")
	step("counter sale")
	firstSale := time.Since(started)

	// 5. Open the pickup store: list the product, save the store details
	// (the #144 path) and reload them, then go live.
	redirect("list product online", http.MethodPost, "/products/"+product+"/online", url.Values{
		"onlinePrice": {"10.00"}, "published": {"1"}, "pickup": {"1"},
	}, "/products/"+product)
	page("store settings", owner, "/online-store", `name="slug"`)
	details := url.Values{
		"name": {"Golden Path Goods"}, "slug": {"golden-path-goods"}, "description": {"Tea, snacks and groceries ☕"},
		"email": {"hello@example.test"}, "phone": {"(555) 010-0199"},
		"pickup-address": {"12 Main St\r\nSuite 4\r\nPhoenix, AZ"}, "arrival-instructions": {"Use the side door.\r\nShow your order number."},
	}
	redirect("save store details", http.MethodPost, "/online-store", details, "/online-store?saved=1")
	page("reload store details", owner, "/online-store", `value="Golden Path Goods"`, "golden-path-goods", "Suite 4", "(555) 010-0199")
	redirect("publish store", http.MethodPost, "/online-store", url.Values{"action": {"publish"}}, "/online-store?saved=live")
	step("store opened")

	// 6. A customer places an online pickup order.
	if rec := shopper.do(http.MethodPost, "/shop/golden-path-goods/cart", url.Values{"qty_" + product: {"2"}}); rec.Code != http.StatusOK {
		t.Fatalf("add to cart: status %d", rec.Code)
	}
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page("checkout", shopper, "/shop/golden-path-goods/cart/checkout"))
	if quote == nil {
		t.Fatal("checkout has no quote")
	}
	placed := shopper.do(http.MethodPost, "/shop/golden-path-goods/cart/checkout", url.Values{
		"quote": {html.UnescapeString(quote[1])}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"},
	})
	if placed.Code != http.StatusCreated || !strings.Contains(placed.Body.String(), "Order received") {
		t.Fatalf("place pickup order: status %d", placed.Code)
	}
	step("online pickup order")

	// 7. The owner accepts it from the pickup queue.
	var orderID, version int
	if err := pool.QueryRow(ctx, `
		SELECT pw.order_id, pw.version FROM pickup_workflows pw
		JOIN orders o ON o.id = pw.order_id
		JOIN workspaces w ON w.id = o.workspace_id
		WHERE w.name = 'Golden Path Goods'`).Scan(&orderID, &version); err != nil {
		t.Fatalf("find the pickup order: %v", err)
	}
	queue := handlers.PickupQueuePath
	page("pickup queue", owner, queue, "Ana Lee", "Accept")
	owner.expect(http.MethodPost, queue+"/"+strconv.Itoa(orderID), url.Values{
		"action": {"accept"}, "version": {strconv.Itoa(version)}, "event": {"golden-path-accept-1"}, "estimate": {"15"},
	}, queue, "", "")
	var state string
	if err := pool.QueryRow(ctx, `SELECT stage FROM pickup_workflows WHERE order_id = $1`, orderID).Scan(&state); err != nil || state != "accepted" {
		t.Fatalf("pickup order stage = %q (error %v), want accepted", state, err)
	}
	step("owner accepted")

	t.Logf("golden path: sign-up to first sale %s; whole path %s; steps: %s",
		firstSale.Round(time.Millisecond), time.Since(started).Round(time.Millisecond), strings.Join(timings, ", "))
}
