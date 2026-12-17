package main

import (
	"context"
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
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Scheduled pickup times through the real router (#531): only an owner or
// admin sets them, checkout lists open times and requires one, the chosen
// time is stored and shown on the confirmation and to staff, and a time
// that was taken after checkout loaded is refused with the cart kept.
func TestPickupSlotsCheckout(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_slots")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "slots-owner@example.test")
	ws := owner.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "slots-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signedIn := func(u domain.User, token string) *browser {
		t.Helper()
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	office := signedIn(owner.User, strings.Repeat("s", 43))
	staff := signedIn(member, strings.Repeat("t", 43))

	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "slots-shop", DisplayName: "Slots Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	tea, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws, SKU: "TEA", Name: "Green Tea", Category: "Grocery", Unit: "each",
		StockQuantity: 10, Status: domain.ProductStatusActive,
	}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, tea.ID, repository.OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	const shop = "/shop/slots-shop"
	const settings = "/online-store"
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	addToCart := func() {
		t.Helper()
		if rec := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + strconv.Itoa(tea.ID): {"1"}}); rec.Code >= 400 {
			t.Fatalf("add to cart: %d", rec.Code)
		}
	}
	quoteRE := regexp.MustCompile(`name="quote" value="([^"]+)"`)
	optionRE := regexp.MustCompile(`<option value="([^"]+)"`)
	checkout := func() (body, quote string, slots []string) {
		t.Helper()
		body = shopper.page(shop + "/cart/checkout")
		if m := quoteRE.FindStringSubmatch(body); m != nil {
			quote = m[1]
		}
		for _, m := range optionRE.FindAllStringSubmatch(body, -1) {
			slots = append(slots, m[1])
		}
		return body, quote, slots
	}
	place := func(quote, slot string) (int, string) {
		t.Helper()
		form := url.Values{"quote": {quote}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}}
		if slot != "" {
			form.Set("slot", slot)
		}
		rec := shopper.do(http.MethodPost, shop+"/cart/checkout", form)
		return rec.Code, rec.Body.String()
	}
	addToCart()

	// Only an owner or admin sets pickup times; bad values are refused.
	good := url.Values{"action": {"pickup-slots"}, "slot-minutes": {"60"}, "slot-capacity": {"1"}}
	if rec := staff.do(http.MethodPost, settings, good); rec.Code != http.StatusForbidden {
		t.Errorf("a member saved pickup times: %d", rec.Code)
	}
	if n := count(`SELECT count(*) FROM storefront_pickup_slots WHERE workspace_id = $1`, ws); n != 0 {
		t.Fatalf("a refused save left %d rows", n)
	}
	office.expect(http.MethodPost, settings, url.Values{"action": {"pickup-slots"}, "slot-minutes": {"3"}, "slot-capacity": {"1"}}, settings, "pickup-error", "slots")
	office.expect(http.MethodPost, settings, url.Values{"action": {"pickup-slots"}, "slot-minutes": {"30"}, "slot-capacity": {"0"}}, settings, "pickup-error", "slots")

	// With no hours the store keeps taking orders without a time, even
	// though slot settings are saved.
	office.expect(http.MethodPost, settings, good, settings, "saved", "slots")
	if body, quote, slots := checkout(); quote == "" || len(slots) != 0 || strings.Contains(body, `name="slot"`) {
		t.Fatalf("with no pickup hours checkout should not ask for a time:\n%s", body)
	}

	// All-day hours every day, so the rest doesn't depend on the clock.
	allDay := url.Values{"action": {"pickup-hours"}, "prep": {"0"}, "cutoff": {"0"}}
	for d := 0; d < 7; d++ {
		allDay.Set("opens-"+strconv.Itoa(d), "00:00")
		allDay.Set("closes-"+strconv.Itoa(d), "00:00")
	}
	office.expect(http.MethodPost, settings, allDay, settings, "saved", "pickup")
	if body := office.page(settings); !strings.Contains(body, "open pickup times") || !strings.Contains(body, `name="slot-minutes"`) {
		t.Error("settings should show the pickup times form and how many times are open")
	}

	body, quote, slots := checkout()
	if len(slots) < 2 || !strings.Contains(body, `name="slot"`) {
		t.Fatalf("checkout should list pickup times:\n%s", body)
	}
	first, second := slots[0], slots[1] // the empty "Choose a time" option has no value to match
	firstAt, err := time.Parse(time.RFC3339, first)
	if err != nil {
		t.Fatalf("slot value %q: %v", first, err)
	}

	// No time chosen: no order, and the form asks again.
	if code, page := place(quote, ""); code != http.StatusBadRequest || !strings.Contains(page, "Choose a pickup time") {
		t.Errorf("order with no time: %d", code)
	}
	if n := count(`SELECT count(*) FROM orders WHERE workspace_id = $1`, ws); n != 0 {
		t.Fatalf("a refused order left %d orders", n)
	}

	// Choosing a time places the order, and the time is stored and shown.
	body, quote, _ = checkout()
	code, page := place(quote, first)
	if code != http.StatusCreated || !strings.Contains(page, "Pickup time:") {
		t.Fatalf("order with a time: %d\n%s", code, page)
	}
	var notes string
	if err := pool.QueryRow(ctx, `SELECT o.notes FROM orders o JOIN pickup_order_slots p ON p.order_id = o.id WHERE o.workspace_id = $1 AND p.slot_start = $2`, ws, firstAt).Scan(&notes); err != nil {
		t.Fatalf("the order should hold its slot: %v", err)
	}
	if !strings.Contains(notes, "Pickup time:") {
		t.Errorf("staff should see the time on the order: %q", notes)
	}
	if n := count(`SELECT count(*) FROM tasks WHERE workspace_id = $1 AND notes LIKE 'Pickup time %'`, ws); n != 1 {
		t.Errorf("the pickup task should start with the time, got %d", n)
	}

	// The time is full now: not listed, and a direct post for it is
	// refused with the cart kept and no second order.
	addToCart()
	body, quote, slots = checkout()
	for _, s := range slots {
		if s == first {
			t.Errorf("a full time is still offered")
		}
	}
	cart := shopper.cookies["aum_cart"]
	if code, page := place(quote, first); code != http.StatusConflict || !strings.Contains(page, "no longer available") {
		t.Errorf("order for a full time: %d", code)
	}
	if n := count(`SELECT count(*) FROM orders WHERE workspace_id = $1`, ws); n != 1 || shopper.cookies["aum_cart"] != cart || cart == "" {
		t.Error("a refused order must create nothing and keep the cart")
	}
	if code, _ := place(quote, second); code != http.StatusCreated {
		t.Errorf("order for the next time: %d", code)
	}
}
