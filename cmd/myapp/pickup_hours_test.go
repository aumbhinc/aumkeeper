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
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Pickup hours, closed days and the merchant's pause through the real
// router (#523): the owner sets them on Online store, shoppers see why
// they can't order, a pause after checkout loads refuses the direct POST
// with the cart kept and no order, orders already placed stay reachable,
// members can't pause, and the pause is in the audit history.
func TestPickupHoursAndPause(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_hours")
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
	owner := newAccount(t, ctx, pool, "hours-owner@example.test")
	ws := owner.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "hours-member@example.test")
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
	office := signedIn(owner.User, strings.Repeat("h", 43))
	staff := signedIn(member, strings.Repeat("m", 43))

	store := repository.Storefront{WorkspaceID: ws, Slug: "hours-shop", DisplayName: "Hours Shop", PickupAddress: "12 Main St", Enabled: true}
	if err := repository.SaveStorefront(ctx, pool, ws, store); err != nil {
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
	const shop = "/shop/hours-shop"
	const settings = "/online-store"
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + strconv.Itoa(tea.ID): {"1"}}); rec.Code >= 400 {
		t.Fatalf("add to cart: %d", rec.Code)
	}
	quoteRE := regexp.MustCompile(`name="quote" value="([^"]+)"`)
	checkout := func() (string, string) {
		t.Helper()
		body := shopper.page(shop + "/cart/checkout")
		if m := quoteRE.FindStringSubmatch(body); m != nil {
			return body, m[1]
		}
		return body, ""
	}
	orders := `SELECT count(*) FROM orders WHERE workspace_id = $1`
	place := func(quote string) (int, string) {
		t.Helper()
		rec := shopper.do(http.MethodPost, shop+"/cart/checkout", url.Values{"quote": {quote}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}})
		return rec.Code, rec.Body.String()
	}

	// No hours set: orders open at any time, and the owner is told so.
	if body := office.page(settings); !strings.Contains(body, "No pickup hours are set") || !strings.Contains(body, "Pause pickup orders") {
		t.Fatal("settings should explain that no hours means any time, and offer a pause")
	}
	// All-day hours every day, so the rest doesn't depend on the clock.
	allDay := url.Values{"action": {"pickup-hours"}, "prep": {"20"}, "cutoff": {"0"}}
	for d := 0; d < 7; d++ {
		allDay.Set("opens-"+strconv.Itoa(d), "00:00")
		allDay.Set("closes-"+strconv.Itoa(d), "00:00")
	}
	office.expect(http.MethodPost, settings, allDay, settings, "saved", "pickup")
	if n := count(`SELECT count(*) FROM storefront_pickup_hours WHERE workspace_id = $1 AND opens_minute = 0 AND closes_minute = 1440`, ws); n != 7 {
		t.Fatalf("saved %d all-day rows, want 7", n)
	}
	if body := office.page(settings); !strings.Contains(body, "Customers can place pickup orders now.") || !strings.Contains(body, `value="20"`) {
		t.Fatal("settings should show the store open now and the prep time")
	}
	if body := shopper.page(shop); !strings.Contains(body, "Pickup hours") || !strings.Contains(body, "Monday: all day") || !strings.Contains(body, "about 20 minutes") {
		t.Error("the shop should list the pickup hours and the prep time")
	}
	bad := url.Values{"action": {"pickup-hours"}, "opens-1": {"09:00"}}
	office.expect(http.MethodPost, settings, bad, settings, "pickup-error", "hours")

	// An order before any pause: it stays reachable while paused.
	body, quote := checkout()
	if quote == "" {
		t.Fatalf("checkout should take orders while open:\n%s", body)
	}
	if code, page := place(quote); code != http.StatusCreated {
		t.Fatalf("first order: %d\n%s", code, page)
	}
	var firstOrder int
	if err := pool.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id = $1`, ws).Scan(&firstOrder); err != nil {
		t.Fatal(err)
	}
	token, err := repository.IssuePickupStatusLink(ctx, pool, ws, firstOrder, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Checkout loads, then the owner pauses. The direct POST is refused,
	// explained, makes no order and keeps the cart.
	if rec := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + strconv.Itoa(tea.ID): {"1"}}); rec.Code >= 400 {
		t.Fatalf("add to cart again: %d", rec.Code)
	}
	_, stale := checkout()
	if stale == "" {
		t.Fatal("checkout should load before the pause")
	}
	if rec := staff.do(http.MethodPost, settings, url.Values{"action": {"pickup-pause"}}); rec.Code != http.StatusForbidden {
		t.Errorf("a member paused pickup orders: %d", rec.Code)
	}
	office.expect(http.MethodPost, settings, url.Values{"action": {"pickup-pause"}}, settings, "saved", "paused")
	before := count(orders, ws)
	cart := shopper.cookies["aum_cart"]
	if code, page := place(stale); code != http.StatusConflict || !strings.Contains(page, "paused pickup orders") || !strings.Contains(page, "No order was placed") {
		t.Errorf("order after pause: %d\n%s", code, page)
	}
	if count(orders, ws) != before || shopper.cookies["aum_cart"] != cart || cart == "" {
		t.Error("a refused order must create nothing and keep the cart")
	}
	if body, quote := checkout(); quote != "" || !strings.Contains(body, "paused pickup orders") {
		t.Error("checkout should explain the pause and offer no order form")
	}
	if !strings.Contains(shopper.page(shop), "paused pickup orders") {
		t.Error("the shop should say pickup orders are paused")
	}
	if rec := shopper.do(http.MethodGet, handlers.PickupStatusPath("hours-shop", token), nil); rec.Code != http.StatusOK {
		t.Errorf("an existing order's status page while paused: %d", rec.Code)
	}
	if body := office.page("/data/audit"); !strings.Contains(body, "pickup orders") {
		t.Error("the pause should be in the audit history")
	}

	// Resume, then close today: closed with its note, no order form.
	office.expect(http.MethodPost, settings, url.Values{"action": {"pickup-resume"}}, settings, "saved", "resumed")
	if _, quote := checkout(); quote == "" {
		t.Fatal("checkout should take orders again after resuming")
	}
	today := time.Now().In(config.Location()).Format(time.DateOnly)
	office.expect(http.MethodPost, settings, url.Values{"action": {"pickup-closure-add"}, "day": {today}, "note": {"Inventory day"}}, settings, "saved", "closure")
	if body, quote := checkout(); quote != "" || !strings.Contains(body, "closed today (Inventory day)") {
		t.Errorf("checkout on a closed day should explain it and offer no form:\n%s", body)
	}
	if body := office.page(settings); !strings.Contains(body, today+": Inventory day") {
		t.Error("settings should list the closed day")
	}
	office.expect(http.MethodPost, settings, url.Values{"action": {"pickup-closure-remove"}, "day": {today}}, settings, "saved", "closure")
	if _, quote := checkout(); quote == "" {
		t.Error("removing the closed day should reopen checkout")
	}
	if n := count(`SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND subject = 'pickup orders'`, ws); n != 2 {
		t.Errorf("pause and resume: %d audit events, want 2", n)
	}
}
