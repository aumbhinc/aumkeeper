package main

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
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// #1302: online checkout offers an optional note for the store. A note on
// two lines is refused with the cart and what was typed kept; a good note
// lands on the order and first on the pickup task.
func TestCheckoutNoteForTheStore(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_checkout_note")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "note-owner@example.test")
	ws := owner.Workspace.ID
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx,
		domain.Product{WorkspaceID: ws, Name: "Curry", SKU: "CURRY", Price: 12, StockQuantity: 9, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 1200, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "curry-house", DisplayName: "Curry House", PickupAddress: "12 Old Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &sentMail{}), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := shopper.do(http.MethodPost, "/shop/curry-house/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"1"}}); rec.Code != http.StatusOK {
		t.Fatalf("add to cart: status %d", rec.Code)
	}
	page := shopper.page("/shop/curry-house/cart/checkout")
	for _, want := range []string{`name="note"`, `maxlength="200"`, "Note for the store", "For a food allergy, please also tell the store when you pick up.", "Name, email and phone are required."} {
		if !strings.Contains(page, want) {
			t.Fatalf("checkout should show %q", want)
		}
	}
	match := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page)
	if match == nil {
		t.Fatal("checkout has no quote")
	}
	submit := func(note string) *httptest.ResponseRecorder {
		form := url.Values{"quote": {html.UnescapeString(match[1])}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}, "note": {note}}
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/curry-house/cart/checkout", strings.NewReader(form.Encode()))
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
	orders := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	bad := submit("No onions\nCall me")
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "Keep your note for the store to one line of up to 200 characters.") ||
		!strings.Contains(bad.Body.String(), `value="Ana Lee"`) {
		t.Fatalf("two-line note: status %d %s", bad.Code, bad.Body)
	}
	if n := orders(); n != 0 {
		t.Fatalf("a refused note placed %d orders", n)
	}

	good := submit("No onions, extra napkins <b>please</b>")
	if good.Code != http.StatusCreated {
		t.Fatalf("place order: status %d %s", good.Code, good.Body)
	}
	var orderNotes, taskNotes string
	if err := pool.QueryRow(ctx, `SELECT o.notes, t.notes FROM orders o JOIN tasks t ON t.pickup_order_id = o.id WHERE o.workspace_id = $1`, ws).Scan(&orderNotes, &taskNotes); err != nil {
		t.Fatal(err)
	}
	const note = "No onions, extra napkins <b>please</b>"
	if !strings.Contains(orderNotes, "Customer note: "+note) || !strings.HasPrefix(taskNotes, `Customer note: "`+note+`" · `) {
		t.Errorf("order notes %q, task notes %q", orderNotes, taskNotes)
	}

	// #1322: the owner's Orders and Tasks pages show the note as text.
	var orderID int
	if err := pool.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id = $1`, ws).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("n", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	for _, path := range []string{"/orders?id=" + strconv.Itoa(orderID), "/tasks", "/orders/pickups"} {
		body := office.page(path)
		if !strings.Contains(body, "extra napkins &lt;b&gt;please&lt;/b&gt;") || strings.Contains(body, "<b>please</b>") {
			t.Errorf("%s should show the note as escaped text", path)
		}
	}
	// The kitchen works from the list, so it says what to make as well (#1554).
	if body := office.page("/orders/pickups"); !strings.Contains(body, `<ul class="pickup-items" aria-label="Items"><li>1 × `) {
		t.Error("the pickup list doesn't say what to make")
	}
}
