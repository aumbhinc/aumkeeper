package main

// #1335: what the server writes about a business's money uses that
// business's currency, signed-out store pages included. An NPR store never
// shows "$"; a US store still does.

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestStoreCurrency(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	for _, tc := range []struct{ code, price, raised, sale, total, cost, book string }{
		{"NPR", "Rs 1,23,456.00", "Rs 1,23,500.00", "Rs 1,23,500.00", "Rs 2,47,000.00", "Rs 1,000.00", "Rs 1,23,500.00"},
		// As before #1335: store pages, order messages and notes write
		// dollars without separators; history lines, the digest and invoice
		// emails (cost, book) with them.
		{"USD", "$123456.00", "$123500.00", "$123500.00", "$247000.00", "$1,000.00", "$123,500.00"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			testStoreCurrency(t, dbURL, tc.code, tc.price, tc.raised, tc.sale, tc.total, tc.cost, tc.book)
		})
	}
}

func testStoreCurrency(t *testing.T, dbURL, code, price, raised, sale, total, cost, book string) {
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_store_currency_"+strings.ToLower(code))
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@currency.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Set before anything is priced: the currency is fixed after that.
	if code == "NPR" {
		exec(`UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, ws)
	}
	exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, owner.User.ID)

	// check: the text shows want, and an NPR business never shows a dollar.
	check := func(what, got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: missing %q in:\n%s", what, w, got)
			}
		}
		if code == "NPR" {
			if i := strings.Index(got, "$"); i >= 0 {
				t.Errorf("%s: shows a dollar sign near %q", what, got[max(0, i-80):min(len(got), i+40)])
			}
		}
	}

	products := services.NewProductService(repository.NewProductRepository(repos))
	p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, Name: "Carpet", SKU: "CARPET", Unit: "each",
		Price: 123456, Cost: 1000, StockQuantity: 50, Status: domain.ProductStatusActive}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 12345600, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "carpets", DisplayName: "Carpets", PickupAddress: "12 Old Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	// Parked before the price change below.
	parked := &services.ParkedSales{Store: repository.NewParkedSales(repos), Products: products}
	parkedSale, err := parked.Park(ctx, ws, owner.User, "Ana", services.ParkedCart{WalkIn: true, Currency: code,
		Lines: []services.ParkedLine{{ProductID: p.ID, Qty: 1}}})
	if err != nil {
		t.Fatal(err)
	}

	mails := &sentMail{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mails), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	item := url.Values{"qty_" + strconv.Itoa(p.ID): {"2"}}

	check("storefront", shopper.page("/shop/carpets"), price, `data-symbol="`+currency.For(code).Symbol+`"`)
	check("product", shopper.page("/shop/carpets/p/"+strconv.Itoa(p.ID)), price)
	if rec := shopper.do(http.MethodPost, "/shop/carpets/cart", item); rec.Code != http.StatusOK {
		t.Fatalf("add to cart: %d", rec.Code)
	} else {
		check("cart", rec.Body.String(), price+" each")
	}
	check("storefront with cart", shopper.page("/shop/carpets"), "2 items")

	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`)
	checkout := shopper.page("/shop/carpets/cart/checkout")
	check("checkout", checkout, "Place pickup order · ")
	submit := func(page string) *httptest.ResponseRecorder {
		match := quote.FindStringSubmatch(page)
		if match == nil {
			t.Fatal("checkout has no quote")
		}
		form := url.Values{"quote": {html.UnescapeString(match[1])}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}}
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/carpets/cart/checkout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for name, value := range shopper.cookies {
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	exec(`UPDATE products SET online_price = 123500, price = 123500 WHERE id = $1`, p.ID)
	refused := submit(checkout)
	if refused.Code != http.StatusConflict {
		t.Fatalf("changed price: %d %s", refused.Code, refused.Body)
	}
	check("price changed at checkout", refused.Body.String(), "Your total was ", total)
	check("price changed in cart", shopper.page("/shop/carpets/cart"), "changed from "+price+" to "+raised)

	placed := submit(shopper.page("/shop/carpets/cart/checkout"))
	if placed.Code != http.StatusCreated {
		t.Fatalf("place order: %d %s", placed.Code, placed.Body)
	}
	check("order placed", placed.Body.String(), total)
	link := regexp.MustCompile(`href="(/shop/carpets/order\?t=[^"]+)"`).FindStringSubmatch(placed.Body.String())
	if link == nil {
		t.Fatal("no status link")
	}
	check("order status", shopper.page(html.UnescapeString(link[1])), total)

	if len(*mails) != 2 {
		t.Fatalf("sent %d emails, want the owner's and the customer's", len(*mails))
	}
	for _, m := range *mails {
		check("email "+m.Subject, m.Body, total)
		// A business in Nepal that charges no VAT doesn't mention it (#1339).
		if got := strings.Contains(m.Body, "Sales tax: "); got != (code == "USD") || strings.Contains(m.Body, "VAT") {
			t.Errorf("tax line in %q:\n%s", m.Subject, m.Body)
		}
	}

	var notes string
	if err := pool.QueryRow(ctx, `SELECT notes FROM tasks WHERE workspace_id = $1 AND pickup_order_id IS NOT NULL`, ws).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	check("pickup task", notes, total+" due")

	resumed, err := parked.Resume(ctx, ws, parkedSale.ID, owner.User, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(resumed.Changes) != 1 || resumed.Cart.Currency != code {
		t.Fatalf("resumed = %+v", resumed)
	}
	check("parked sale", resumed.Changes[0].Message, "is now "+raised+" each (was "+price+")")

	// A counter sale: the payment that no longer matches, then the change.
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	order := domain.Order{WorkspaceID: ws, WalkIn: true, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}}
	_, err = orders.CreateSale(ctx, order, services.SaleInput{Payments: []services.PaymentInput{{Amount: 1, Method: domain.PayCard}}}, owner.User)
	if err == nil {
		t.Fatal("short payment accepted")
	}
	check("payment mismatch", err.Error(), "The total is now "+sale)
	made, err := orders.CreateSale(ctx, order, services.SaleInput{Tendered: 124000, Payments: []services.PaymentInput{{Amount: 123500, Method: domain.PayCash}}}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	var note string
	if err := pool.QueryRow(ctx, `SELECT p.note FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id WHERE i.order_id = $1`, made.ID).Scan(&note); err != nil {
		t.Fatal(err)
	}
	check("cash note", note, "Cash handed over ", "change "+currency.For(code).Symbol)

	// An overdue invoice, in the digest and in the invoice email.
	exec(`UPDATE invoices SET status = 'unpaid', amount_paid = 0, paid_on = NULL, issue_date = current_date - 10, due_date = current_date - 5 WHERE order_id = $1`, made.ID)
	exec(`UPDATE subscriptions SET status = 'active' WHERE workspace_id = $1`, ws)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	due, err := repository.NewDigestStore(repos).Due(ctx, func(string) (time.Time, bool) { return today, true })
	if err != nil || len(due) != 1 {
		t.Fatalf("digest due = %v, %v", due, err)
	}
	msg, ok := digest.Compose(due[0], digest.Recipient{Email: "owner@currency.test", Prefs: digest.AllOn}, "https://app.test", today)
	if !ok {
		t.Fatal("no digest")
	}
	check("digest", msg.Body, "· "+book+" overdue", "("+book+" · ")

	invoices, err := repository.NewInvoiceRepository(repos).List(ctx, ws, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, inv := range invoices {
		if inv.OrderID == made.ID {
			inv.Customer.Email = "ana@example.test"
			for _, kind := range []string{invoicemail.KindInvoice, invoicemail.KindReminder} {
				check("invoice email "+kind, invoicemail.Compose(inv, kind, "Carpets", "", "", today).Body, book)
			}
		}
	}

	// History lines written for the owner.
	if err := products.SetTiers(ctx, ws, p.ID, 0, []domain.PriceTier{{MinQty: 5, Price: 1000}}, owner.User, true); err != nil {
		t.Fatal(err)
	}
	var summary string
	if err := pool.QueryRow(ctx, `SELECT summary FROM product_events WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, ws).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	check("price history", summary, "5+ "+cost)
}
