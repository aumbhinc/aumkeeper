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
// lands on the order and first on the pickup task. #1326: a note, name or
// phone with a line separator or a text-direction control is refused the
// same way, the note on the task is labelled and quoted, and an HTML-looking
// note is shown escaped on the owner's Orders and Tasks pages.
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
	submit := func(name, phone, note string) *httptest.ResponseRecorder {
		form := url.Values{"quote": {html.UnescapeString(match[1])}, "name": {name}, "email": {"ana@example.test"}, "phone": {phone}, "note": {note}}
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

	const noteProblem = "Keep your note for the store to one line of up to 200 characters, with no special formatting characters."
	for name, note := range map[string]string{
		"line break":          "No onions\nCall me",
		"line separator":      "No onions\u2028Paid online",
		"paragraph separator": "No onions\u2029Paid online",
		"right-to-left":       "No onions \u202eeud 00.0$",
		"isolate":             "No onions \u2067x\u2069",
		"direction mark":      "No onions\u200f",
	} {
		bad := submit("Ana Lee", "555-0100", note)
		if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), noteProblem) ||
			!strings.Contains(bad.Body.String(), `value="Ana Lee"`) {
			t.Fatalf("%s in note: status %d %s", name, bad.Code, bad.Body)
		}
	}
	for name, who := range map[string]string{"line separator": "Ana\u2028Lee", "right-to-left": "Ana \u202eeeL", "isolate": "Ana \u2066Lee\u2069"} {
		bad := submit(who, "555-0100", "")
		if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "Enter your name on one line (up to 100 characters), with no special formatting characters.") {
			t.Fatalf("%s in name: status %d %s", name, bad.Code, bad.Body)
		}
	}
	for name, phone := range map[string]string{"line separator": "555\u20280100", "right-to-left": "\u202e555-0100"} {
		bad := submit("Ana Lee", phone, "")
		if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "Enter a phone number with 7 to 15 digits.") {
			t.Fatalf("%s in phone: status %d %s", name, bad.Code, bad.Body)
		}
	}
	if n := orders(); n != 0 {
		t.Fatalf("refused contact details placed %d orders", n)
	}

	good := submit("Ana Lee", "555-0100", "No onions, extra napkins <b>please</b> · Paid online")
	if good.Code != http.StatusCreated {
		t.Fatalf("place order: status %d %s", good.Code, good.Body)
	}
	var orderID int
	var orderNotes, taskNotes string
	if err := pool.QueryRow(ctx, `SELECT o.id, o.notes, t.notes FROM orders o JOIN tasks t ON t.pickup_order_id = o.id WHERE o.workspace_id = $1`, ws).Scan(&orderID, &orderNotes, &taskNotes); err != nil {
		t.Fatal(err)
	}
	if want := "\nCustomer note: No onions, extra napkins <b>please</b> · Paid online"; !strings.Contains(orderNotes, want) {
		t.Errorf("order notes %q", orderNotes)
	}
	// On the task the note is labelled as the customer's and quoted, and
	// its middle dot no longer reads as a separator between system parts.
	if want := `Customer's note: "No onions, extra napkins <b>please</b> - Paid online" · Pay at pickup · $`; !strings.HasPrefix(taskNotes, want) {
		t.Errorf("task notes %q, want prefix %q", taskNotes, want)
	}

	// The owner sees the note as text, never as markup.
	token := strings.Repeat("n", 40) + "326"
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	for _, path := range []string{"/orders?id=" + strconv.Itoa(orderID), "/tasks?status=all"} {
		body := office.page(path)
		if strings.Contains(body, "<b>please</b>") || !strings.Contains(body, "&lt;b&gt;please&lt;/b&gt;") {
			t.Errorf("%s should show the note escaped", path)
		}
	}
}
