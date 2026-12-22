package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// failingCheckoutMail refuses every email, like a mail server that is down.
type failingCheckoutMail struct{}

func (failingCheckoutMail) Send(context.Context, mail.Message) error {
	return errors.New("mail server down")
}

// Guest checkout recovers without ambiguity (#528): bad contact details
// come back with what was typed and an error summary; a changed price
// needs a fresh look at the new total; a sold-out item keeps the cart; a
// failed email is never claimed as sent; and a repeated submit says the
// order was placed once. Each refusal places no order and takes no stock.
func TestGuestCheckoutRecovery(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("r", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_checkout_recovery")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "recovery-owner@example.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "recovery-shop", DisplayName: "Recovery Shop",
		PickupAddress: "5 Elm St", PublicPhone: "555-0199", ContactEmail: "shop@example.test", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	jam, err := repository.NewProductRepository(repository.New(pool)).Create(ctx, domain.Product{
		WorkspaceID: ws, SKU: "JAM", Name: "Fig Jam", Category: "Grocery", Unit: "each", StockQuantity: 5, Status: domain.ProductStatusActive,
	}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	publish := func(cents int64) {
		t.Helper()
		if err := repository.SaveOnlinePublishing(ctx, pool, ws, jam.ID, repository.OnlinePublishing{Published: true, PriceCents: cents, Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	publish(500)
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, failingCheckoutMail{}), false)
	const shop = "/shop/recovery-shop"
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + strconv.Itoa(jam.ID): {"1"}}); rec.Code >= 400 {
		t.Fatalf("add to cart: %d", rec.Code)
	}
	quoteRE := regexp.MustCompile(`name="quote" value="([^"]+)"`)
	quoteIn := func(body string) string {
		t.Helper()
		m := quoteRE.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no order form on the page:\n%s", body)
		}
		return m[1]
	}
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	orders := `SELECT count(*) FROM orders WHERE workspace_id = $1`
	stock := `SELECT stock_quantity FROM products WHERE workspace_id = $1`
	place := func(quote, name, email string) (int, string) {
		t.Helper()
		rec := shopper.do(http.MethodPost, shop+"/cart/checkout", url.Values{"quote": {quote}, "name": {name}, "email": {email}, "phone": {"555-0100"}})
		return rec.Code, rec.Body.String()
	}

	checkout := shopper.page(shop + "/cart/checkout")
	for _, want := range []string{"Pay at the store when you pick up.", "Place pickup order · $5.00", "Total due at pickup", "5 Elm St", "Name, email and phone are required"} {
		if !strings.Contains(checkout, want) {
			t.Errorf("checkout should say %q", want)
		}
	}
	if !strings.Contains(shopper.page(shop+"/cart"), "Pay at the store when you pick up.") {
		t.Error("the cart should say how payment works")
	}

	// A bad email comes back with what was typed and a summary.
	code, body := place(quoteIn(checkout), "Ana Lee", "not-an-email")
	if code != http.StatusBadRequest || !strings.Contains(body, "Check your details. No order was placed.") ||
		!strings.Contains(body, `href="#checkout-email"`) || !strings.Contains(body, `value="Ana Lee"`) ||
		!strings.Contains(body, `value="not-an-email"`) || !regexp.MustCompile(`id="checkout-email"[^>]*aria-invalid="true"`).MatchString(body) {
		t.Errorf("bad email: %d\n%s", code, body)
	}
	if count(orders) != 0 {
		t.Fatal("a bad email placed an order")
	}

	// The price changes while checkout is open: the new total is shown
	// and the shopper places the order again on purpose.
	stale := quoteIn(shopper.page(shop + "/cart/checkout"))
	publish(600)
	code, body = place(stale, "Ana Lee", "ana@example.test")
	if code != http.StatusConflict || !strings.Contains(body, "Your total was $5.00") || !strings.Contains(body, "Place pickup order · $6.00") ||
		!strings.Contains(body, `value="ana@example.test"`) {
		t.Errorf("changed price: %d\n%s", code, body)
	}
	if count(orders) != 0 || count(stock) != 5 {
		t.Fatal("a changed price placed an order or took stock")
	}
	fresh := quoteIn(body)

	// Sold out between checkout and submit: no order, cart kept.
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 0 WHERE id = $1`, jam.ID); err != nil {
		t.Fatal(err)
	}
	cart := shopper.cookies["aum_cart"]
	if code, body := place(fresh, "Ana Lee", "ana@example.test"); code != http.StatusConflict || !strings.Contains(body, "No order was placed") {
		t.Errorf("sold out: %d\n%s", code, body)
	}
	if count(orders) != 0 || shopper.cookies["aum_cart"] != cart || cart == "" {
		t.Fatal("a sold-out submit should keep the cart and place nothing")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 5 WHERE id = $1`, jam.ID); err != nil {
		t.Fatal(err)
	}

	// Placed, with the email failing: the page never claims it was sent.
	code, body = place(fresh, "Ana Lee", "ana@example.test")
	if code != http.StatusCreated {
		t.Fatalf("place order: %d\n%s", code, body)
	}
	for _, want := range []string{"Order received. Wait for the store to confirm it’s ready before traveling.", "ORD-", "Track your order",
		"We couldn’t confirm that an email was sent", "Call 555-0199", "shop@example.test", "Pay at the store when you pick up."} {
		if !strings.Contains(body, want) {
			t.Errorf("confirmation should say %q", want)
		}
	}
	if strings.Contains(body, "We sent a confirmation") {
		t.Error("a failed email must not be claimed as sent")
	}

	// The same submit again (double tap, refresh, lost response): one
	// order, one stock movement, and no order details on the repeat.
	code, body = place(fresh, "Ana Lee", "ana@example.test")
	if code != http.StatusConflict || !strings.Contains(body, "You already placed this order") || !strings.Contains(body, shop+"/order") || strings.Contains(body, "ORD-") || strings.Contains(body, "Fig Jam") {
		t.Errorf("repeat submit: %d\n%s", code, body)
	}
	if count(orders) != 1 || count(stock) != 4 {
		t.Errorf("after a repeat: %d orders, stock %d; want 1 and 4", count(orders), count(stock))
	}
}
