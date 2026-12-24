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

	"aumkeeper/api"
	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestNepalFirstSale is the acceptance path of #1345 and #1531, through the
// real routes only: an owner registers a business in Nepal, sets VAT and a
// PAN, prices a product in rupees, publishes the store, a customer orders,
// the owner takes a bank transfer at handover, and the receipt, stock,
// books and profit agree to the paisa. A dollar sign on any page fails it.
//
// Worked by hand: 2 shawls at Rs 2,260.00 with 13% VAT inside is
// Rs 4,520.00, of which VAT Rs 520.00 and net sales Rs 4,000.00. They cost
// Rs 1,200.00 each, so gross profit is Rs 1,600.00.
func TestNepalFirstSale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("n", 32))
	t.Setenv("ADMIN_EMAILS", "")
	t.Setenv("STRIPE_SECRET_KEY", "") // nothing here needs Stripe
	undo, ok := currency.Offer("NP")
	if !ok {
		t.Fatal("Nepal is not registered")
	}
	defer undo()
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_npr_first_sale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	// The same page sets main() builds: one per currency.
	tmpl := loadTemplates(t)
	sets, err := api.CurrencyTemplates(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	pages := render.NewRenderer(tmpl, false)
	for code, set := range sets {
		pages.AddCurrency(code, set)
	}
	app := secureHandler(buildRoutesWithMailer(pages, pool, mailer), false)
	owner := &browser{t: t, app: app, cookies: map[string]string{}}
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}

	script := regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>`)
	rupeesOnly := func(name, body string, want ...string) {
		t.Helper()
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("%s: missing %q", name, text)
			}
		}
		// "US$" is AumKeeper's own plan price, always in US dollars.
		if shown := strings.ReplaceAll(script.ReplaceAllString(body, ""), "US$", ""); strings.Contains(shown, "$") {
			i := strings.Index(shown, "$")
			t.Errorf("%s: shows a dollar sign near %q", name, shown[max(0, i-80):min(len(shown), i+40)])
		}
	}
	redirect := func(name, path string, form url.Values, want string) string {
		t.Helper()
		rec := owner.do(http.MethodPost, path, form)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, want) {
			t.Fatalf("%s: status %d, redirect %q, want 303 to %q\n%s", name, rec.Code, loc, want, rec.Body)
		}
		return loc
	}

	// 1. Register. The phone reports Nepal's zone by its older name.
	const email = "npr-owner@example.test"
	redirect("request link", "/auth/start", url.Values{"email": {email}}, "/auth/check-email")
	token := regexp.MustCompile(regexp.QuoteMeta(origin+"/auth/verify?token=") + `([^\s]+)`).FindStringSubmatch(mailer.sent[len(mailer.sent)-1].Body)
	if token == nil {
		t.Fatal("sign-in email has no link")
	}
	redirect("confirm email", "/auth/verify", url.Values{"token": {token[1]}}, "/onboarding")
	redirect("create business", "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Kathmandu Fashion"},
		"timeZone": {"Asia/Katmandu"}, "country": {"NP"}}, "/")
	var ws int
	var place string
	if err := pool.QueryRow(ctx, `SELECT id, concat_ws(' ', country, currency, time_zone) FROM workspaces WHERE name = 'Kathmandu Fashion'`).Scan(&ws, &place); err != nil || place != "NP NPR Asia/Kathmandu" {
		t.Fatalf("business is %q, %v", place, err)
	}

	// 2. VAT and PAN, which the owner enters: nothing is set for them.
	settings := owner.page("/addorder/tax")
	rupeesOnly("tax settings", settings, "13%", "PAN/VAT no.")
	redirect("tax settings", "/addorder/tax", url.Values{"settings": {"1"}, "name": {"VAT"}, "number": {"600000001"}, "rate": {"13"}, "inclusive": {"1"}}, "/addorder/tax?saved=1")

	// 3. A product priced in rupees. Dollars are refused, not relabelled.
	product := url.Values{"name": {"Silk shawl"}, "sku": {"SHAWL"}, "price": {"$2260"}, "cost": {"Rs 1,200"}, "stockQuantity": {"10"}}
	if rec := owner.do(http.MethodPost, "/addproduct?next=order", product); rec.Code == http.StatusSeeOther {
		t.Fatal("a dollar price was accepted in a rupee business")
	}
	product.Set("price", "Rs 2,260")
	loc := redirect("add product", "/addproduct?next=order", product, "/addorder?product=")
	id := regexp.MustCompile(`product=([0-9]+)`).FindStringSubmatch(loc)[1]
	rupeesOnly("product page", owner.page("/products/"+id), "Rs 2,260.00")

	// 4. Publish the store, with a phone number and address in Nepal.
	redirect("list online", "/products/"+id+"/online", url.Values{"onlinePrice": {"Rs 2,260"}, "published": {"1"}, "pickup": {"1"}}, "/products/"+id)
	redirect("store details", "/online-store", url.Values{"name": {"Kathmandu Fashion"}, "slug": {"kathmandu-fashion"},
		"phone": {"+977 9812345678"}, "pickup-address": {"Asan Tole\r\nKathmandu 44600"}}, "/online-store?saved=1")
	redirect("publish", "/online-store", url.Values{"action": {"publish"}}, "/online-store?saved=live")

	// 5. A customer orders two.
	const shop = "/shop/kathmandu-fashion"
	rupeesOnly("storefront", shopper.page(shop), "Rs 2,260.00")
	rupeesOnly("store product", shopper.page(shop+"/p/"+id), "Rs 2,260.00")
	bag := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + id: {"2"}})
	if bag.Code != http.StatusOK {
		t.Fatalf("add to bag: %d", bag.Code)
	}
	rupeesOnly("bag", bag.Body.String(), "Rs 2,260.00")
	checkout := shopper.page(shop + "/cart/checkout")
	rupeesOnly("checkout", checkout, "Rs 4,520.00", "VAT")
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(checkout)
	if quote == nil {
		t.Fatal("checkout has no quote")
	}
	placed := shopper.do(http.MethodPost, shop+"/cart/checkout", url.Values{"quote": {html.UnescapeString(quote[1])},
		"name": {"Maya Shrestha"}, "email": {"maya@example.test"}, "phone": {"+977 9801234567"}})
	if placed.Code != http.StatusCreated {
		t.Fatalf("place order: %d", placed.Code)
	}
	rupeesOnly("order placed", placed.Body.String(), "Rs 4,520.00")

	// 6. The owner prepares it, sees the transfer arrive and hands it over.
	var order int
	if err := pool.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id = $1`, ws).Scan(&order); err != nil {
		t.Fatal(err)
	}
	const queue = handlers.PickupQueuePath
	send := func(n int, action string, extra url.Values) {
		t.Helper()
		var version int
		if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT version FROM pickup_workflows WHERE order_id = $1), 0)`, order).Scan(&version); err != nil {
			t.Fatal(err)
		}
		form := url.Values{"action": {action}, "version": {strconv.Itoa(version)}, "event": {fmt.Sprintf("npr-first-sale-%04d", n)}}
		for k, v := range extra {
			form[k] = v
		}
		want := ""
		if action == "paid" {
			want = "paid"
		}
		owner.expect(http.MethodPost, queue+"/"+strconv.Itoa(order), form, queue, "notice", want)
	}
	send(1, "accept", url.Values{"estimate": {"20"}})
	send(2, "prepare", nil)
	send(3, "ready", nil)
	rupeesOnly("pickup queue", owner.page(queue), "Paid Rs 4,520.00, hand over", "Bank transfer or QR", "eSewa, Khalti or other")
	send(4, "paid", url.Values{"method": {"bank_transfer"}, "reference": {"FP-88123"}, "due": {"452000"}})

	// 7. The receipt, in rupees, with VAT and the seller's number.
	rupeesOnly("receipt", owner.page("/orders/"+strconv.Itoa(order)+"/receipt"), "Rs 4,520.00", "Rs 520.00", "VAT", "600000001", "Bank transfer or QR", "FP-88123")
	rupeesOnly("invoices", owner.page("/invoices"), "Rs 4,520.00")
	rupeesOnly("dashboard", owner.page("/dashboard"))

	// 8. Everything agrees: sale, invoice, payment, stock, books, profit.
	var records string
	if err := pool.QueryRow(ctx, `
		SELECT concat_ws(' ', o.total, o.tax, o.currency, i.amount, i.amount_paid, i.status, i.currency, p.amount, p.method, p.currency, pr.stock_quantity)
		FROM orders o JOIN invoices i ON i.order_id = o.id JOIN invoice_payments p ON p.invoice_id = i.id, products pr
		WHERE o.id = $1 AND pr.id = $2`, order, id).Scan(&records); err != nil ||
		records != "4520.00 520.00 NPR 4520.00 4520.00 paid NPR 4520.00 bank_transfer NPR 8" {
		t.Errorf("records: %q, %v", records, err)
	}
	var debits, credits int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(l.debit_cents), 0)::bigint, COALESCE(sum(l.credit_cents), 0)::bigint
		FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id WHERE j.workspace_id = $1 AND j.posted`, ws).Scan(&debits, &credits); err != nil || debits != credits || debits == 0 {
		t.Errorf("books: debits %d, credits %d, %v", debits, credits, err)
	}
	for code, want := range map[string]int64{
		"4090": -400000, // sales, without VAT
		"2130": -52000,  // VAT to pay
		"5100": 240000,  // cost of what was sold
		"1150": 0,       // nothing owed by the customer
		"1141": 452000,  // received, not in cash
	} {
		var got int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(l.debit_cents - l.credit_cents), 0)::bigint
			FROM accounting_lines l JOIN accounting_journals j ON j.id = l.journal_id JOIN accounting_accounts a ON a.id = l.account_id
			WHERE j.workspace_id = $1 AND j.posted AND a.code = $2`, ws, code).Scan(&got); err != nil || got != want {
			t.Errorf("account %s: %d, want %d (%v)", code, got, want, err)
		}
	}
	now := time.Now()
	reports := repository.NewDashboardRepository(repository.New(pool)).(interface {
		Profit(ctx context.Context, ws int, from, to time.Time) (repository.ProfitSnapshot, error)
	})
	profit, err := reports.Profit(ctx, ws, now.AddDate(0, 0, -2), now.AddDate(0, 0, 2))
	if gross, known := profit.GrossProfit(); err != nil || !known || profit.RevenueCents != 400000 || profit.KnownCostCents != 240000 || gross != 160000 {
		t.Errorf("profit: %+v, %v", profit, err)
	}
	for _, m := range mailer.sent {
		if strings.Contains(m.Body, "$") {
			t.Errorf("email %q shows a dollar sign", m.Subject)
		}
	}
}
