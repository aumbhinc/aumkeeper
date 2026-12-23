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
	if owner.cookies[handlers.SessionCookie] != "" {
		t.Fatal("opening the link alone must not start a session")
	}
	redirect("confirm email", http.MethodPost, "/auth/verify", url.Values{"token": {token[1]}}, "/onboarding")
	if owner.cookies[handlers.SessionCookie] == "" {
		t.Fatal("confirming the link did not start a session")
	}
	step("sign-up")

	// 2. Set up the workspace with its time zone.
	page("workspace setup", owner, "/onboarding", `name="timeZone"`)
	redirect("create workspace", http.MethodPost, "/onboarding", url.Values{
		"fullName": {"Gale Owner"}, "businessName": {"Golden Path Goods"}, "state": {"Arizona"}, "timeZone": {"America/Phoenix"},
	}, handlers.BusinessSetupPath)
	var zone string
	if err := pool.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE name = 'Golden Path Goods'`).Scan(&zone); err != nil || zone != "America/Phoenix" {
		t.Fatalf("workspace time zone = %q (error %v), want America/Phoenix", zone, err)
	}
	step("workspace and time zone")

	// 2b. Address and opening hours, the guided step after setup (#936).
	// Setup suggests no hours (#1259): Monday's box starts empty, and the
	// form says a store without hours takes orders at any time.
	page("business setup", owner, handlers.BusinessSetupPath, "Where and when are you open?", `name="opens-1" value=""`, "takes pickup orders at any time")
	// Open around the clock, so the pickup order later in this test is
	// accepted whatever time CI runs.
	hours := url.Values{"address": {"12 Main St, Phoenix, AZ 85004"}, "phone": {"602 555 0100"}}
	for d := 0; d < 7; d++ {
		hours.Set(fmt.Sprintf("opens-%d", d), "00:00")
		hours.Set(fmt.Sprintf("closes-%d", d), "00:00")
	}
	redirect("save address and hours", http.MethodPost, handlers.BusinessSetupPath, hours, "/dashboard?welcome=1")
	var setupAddress, setupSlug string
	var setupDays int
	if err := pool.QueryRow(ctx, `
		SELECT s.pickup_address, s.slug,
		       (SELECT count(*) FROM storefront_pickup_hours h WHERE h.workspace_id = s.workspace_id)
		FROM storefronts s JOIN workspaces w ON w.id = s.workspace_id WHERE w.name = 'Golden Path Goods'`).
		Scan(&setupAddress, &setupSlug, &setupDays); err != nil || setupAddress != "12 Main St, Phoenix, AZ 85004" || setupSlug != "golden-path-goods" || setupDays != 7 {
		t.Fatalf("business setup saved address %q slug %q days %d (error %v)", setupAddress, setupSlug, setupDays, err)
	}
	step("business location and hours")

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
	page("reload store details", owner, "/online-store", `value="Golden Path Goods"`, `value="golden-path-goods"`,
		"Tea, snacks and groceries ☕", `value="hello@example.test"`, "12 Main St\r\nSuite 4\r\nPhoenix, AZ",
		`value="(555) 010-0199"`, "Use the side door.\r\nShow your order number.")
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
	var lines, qty int
	var total float64
	if err := pool.QueryRow(ctx, `
		SELECT count(oi.*), COALESCE(sum(oi.quantity), 0), o.total FROM orders o
		JOIN order_items oi ON oi.order_id = o.id
		JOIN pickup_workflows pw ON pw.order_id = o.id
		WHERE oi.product_id = $1 GROUP BY o.id`, product).Scan(&lines, &qty, &total); err != nil || lines != 1 || qty != 2 || total != 21.65 {
		t.Fatalf("pickup order holds %d lines, %d units, total %v (error %v); want 1 line of 2 units, total 21.65 (20.00 plus 8.25%% tax)", lines, qty, total, err)
	}
	step("online pickup order")

	// 7. The owner accepts it from the pickup queue.
	queue := handlers.PickupQueuePath
	board := page("pickup queue", owner, queue, "Ana Lee")
	// Signed-in pages bind each POST form to its business (#841): the
	// renderer puts a hidden _business field right after the form tag.
	accept := regexp.MustCompile(`<form method="POST" action="(` + regexp.QuoteMeta(queue) + `/([0-9]+))">` +
		`(?:<input type="hidden" name="_business" value="([^"]*)">)?\s*` +
		`<input type="hidden" name="version" value="([0-9]+)"><input type="hidden" name="event" value="([^"]+)">\s*` +
		`<label>Ready in <input type="number" name="estimate"[^>]*value="([0-9]+)"`).FindStringSubmatch(board)
	if accept == nil || !strings.Contains(board, `name="action" value="accept"`) {
		t.Fatal("pickup queue has no Accept form for the new order")
	}
	orderID, _ := strconv.Atoi(accept[2])
	form := url.Values{
		"action": {"accept"}, "version": {accept[4]}, "event": {html.UnescapeString(accept[5])}, "estimate": {accept[6]},
	}
	if accept[3] != "" {
		form.Set("_business", html.UnescapeString(accept[3]))
	}
	owner.expect(http.MethodPost, accept[1], form, queue, "", "")
	var state string
	if err := pool.QueryRow(ctx, `SELECT stage FROM pickup_workflows WHERE order_id = $1`, orderID).Scan(&state); err != nil || state != "accepted" {
		t.Fatalf("pickup order stage = %q (error %v), want accepted", state, err)
	}
	step("owner accepted")

	summary := fmt.Sprintf("golden path: sign-up to first sale %s; whole path %s; steps: %s",
		firstSale.Round(time.Millisecond), time.Since(started).Round(time.Millisecond), strings.Join(timings, ", "))
	t.Log(summary)
	// CI runs tests without -v, which hides t.Log on a pass, so the timing
	// also goes to the GitHub Actions job summary when one is available.
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			fmt.Fprintf(f, "### Golden path\n\n%s\n", summary)
			f.Close()
		}
	}
}
