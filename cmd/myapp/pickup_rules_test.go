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

// Order rules through the real router (#1556): only an owner or admin sets
// them, the customer sees them before ordering and on the order page, and
// the store's words can't inject markup.
func TestPickupRulesPages(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("PICKUP_EXPIRY_DISABLED", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_rules")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "rules-owner@example.test")
	ws := owner.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "rules-member@example.test")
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
	office, staff := signedIn(owner.User, strings.Repeat("s", 43)), signedIn(member, strings.Repeat("t", 43))
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "rules-shop", DisplayName: "Rules Shop", PickupAddress: "12 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	tea, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws, SKU: "TEA", Name: "Green Tea", Category: "Grocery", Unit: "each", StockQuantity: 10, Status: domain.ProductStatusActive,
	}, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, tea.ID, repository.OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	const shop, settings = "/shop/rules-shop", "/online-store"
	if body := office.page(settings); !strings.Contains(body, `name="accept-hours" min="1" max="168" required inputmode="numeric" value="48"`) || !strings.Contains(body, `name="hold-booked" checked`) ||
		!strings.Contains(body, `name="collect-days" min="0" max="60" required inputmode="numeric" value="0"`) || !strings.Contains(body, "A ready order is kept until you cancel it") {
		t.Error("the form should start from the defaults")
	}
	good := url.Values{"action": {"pickup-rules"}, "accept-hours": {"6"}, "collect-days": {"3"}, "policy-note": {"Call <b>us</b> first."}}
	if rec := staff.do(http.MethodPost, settings, good); rec.Code != http.StatusForbidden {
		t.Errorf("a member saved the rules: %d", rec.Code)
	}
	for _, bad := range []url.Values{
		{"action": {"pickup-rules"}, "accept-hours": {""}, "collect-days": {"3"}},
		{"action": {"pickup-rules"}, "accept-hours": {"6"}, "collect-days": {""}},
		{"action": {"pickup-rules"}, "accept-hours": {"200"}, "collect-days": {"3"}},
	} {
		office.expect(http.MethodPost, settings, bad, settings, "pickup-error", "rules")
	}
	if got, err := repository.PickupRulesFor(ctx, pool, ws); err != nil || got != domain.DefaultPickupRules() {
		t.Fatalf("a refused save changed the rules: %+v %v", got, err)
	}
	office.expect(http.MethodPost, settings, good, settings, "saved", "rules")
	if body := office.page(settings); !strings.Contains(body, "within 6 hours is cancelled") || !strings.Contains(body, "within 3 days") || strings.Contains(body, `name="hold-booked" checked`) {
		t.Error("the page should say what the saved rules do")
	}

	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + strconv.Itoa(tea.ID): {"1"}}); rec.Code >= 400 {
		t.Fatalf("add to cart: %d", rec.Code)
	}
	body := shopper.page(shop + "/cart/checkout")
	if !strings.Contains(body, "The store has 6 hours to accept your order. If it doesn&#39;t") || !strings.Contains(body, "keeps it for 3 days") {
		t.Errorf("checkout should state the rules:\n%s", body)
	}
	if strings.Contains(body, "<b>us</b>") || !strings.Contains(body, "&lt;b&gt;us") {
		t.Error("the store's note must be shown as text")
	}
	quote := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(body)
	if quote == nil {
		t.Fatal("no quote")
	}
	rec := shopper.do(http.MethodPost, shop+"/cart/checkout", url.Values{"quote": {quote[1]}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}})
	link := regexp.MustCompile(`href="([^"]*/order\?t=[^"]+)"`).FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusCreated || link == nil {
		t.Fatalf("order: %d", rec.Code)
	}
	path := link[1][strings.Index(link[1], "/shop/"):]
	if page := shopper.page(path); !strings.Contains(page, "accepted it by") || !strings.Contains(page, "&lt;b&gt;us") {
		t.Errorf("the order page should give the deadline and the note:\n%s", page)
	}
	if page := office.page(handlers.PickupQueuePath); !strings.Contains(page, "Cancelled automatically if not accepted by") {
		t.Error("staff should see the deadline")
	}

	// With automatic cancelling off, no page promises it.
	t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
	if rec := shopper.do(http.MethodPost, shop+"/cart", url.Values{"qty_" + strconv.Itoa(tea.ID): {"1"}}); rec.Code >= 400 {
		t.Fatalf("add to cart: %d", rec.Code)
	}
	if page := shopper.page(shop + "/cart/checkout"); !strings.Contains(page, `name="quote"`) || strings.Contains(page, `id="order-rules"`) || !strings.Contains(page, "&lt;b&gt;us") {
		t.Error("switched off: checkout should show only the store's own note")
	}
	if page := shopper.page(path); strings.Contains(page, "accepted it by") {
		t.Error("switched off: the order page gives a deadline")
	}
	if page := office.page(handlers.PickupQueuePath); strings.Contains(page, "Cancelled automatically") {
		t.Error("switched off: staff see a deadline")
	}
	if page := office.page(settings); !strings.Contains(page, "not cancelled automatically right now") || strings.Contains(page, "Then it is cancelled") {
		t.Error("switched off: the settings promise automatic cancelling")
	}
}
