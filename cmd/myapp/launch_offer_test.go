package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Launch without Stripe: a business that just signed up sees its first year
// for $69, orders Standard to pay in person, and AumKeeper staff activate a
// year for that fee. Specialist is shown as coming soon and can't be ordered.
func TestLaunchOfferInPerson(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_launch_offer")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repository.New(pool)), nil, services.BillingConfig{
		AdminEmails: []string{"staff@aumkeeper.test"},
	})
	r := render.NewRenderer(loadTemplates(t), false)
	mux := http.NewServeMux()
	mux.Handle("/billing", handlers.NewBillingHandler(r, svc))
	mux.Handle("/billing/", handlers.NewBillingHandler(r, svc))
	mux.Handle("/admin/billing", handlers.NewAdminBillingHandler(r, svc))
	mux.Handle("/admin/billing/", handlers.NewAdminBillingHandler(r, svc))

	shop := newAccount(t, ctx, pool, "shop@example.com")
	shop.Role = domain.RoleOwner
	staff := newAccount(t, ctx, pool, "staff@aumkeeper.test")
	staff.Role = domain.RoleOwner
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		sub, err := svc.Subscription(ctx, acct.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *acct.Workspace
		ws.Subscription = sub
		acct.Workspace = &ws
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}

	page := do(shop, http.MethodGet, "/billing", nil).Body.String()
	for _, want := range []string{"Your first year of Standard for $69", "after that the first year is $169", "Order your first year", "Coming soon"} {
		if !strings.Contains(page, want) {
			t.Errorf("billing page missing %q", want)
		}
	}
	if strings.Contains(page, "Review card checkout") {
		t.Error("card checkout must not show without Stripe")
	}

	if strings.Contains(page, "100 spots") || strings.Contains(page, `<option value="specialist"`) {
		t.Error("no spot limit, and Specialist can't be ordered while coming soon")
	}
	if rec := do(shop, http.MethodPost, "/billing/order", url.Values{"plan": {"specialist"}, "locations": {"1"}, "contact_name": {"Ann"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "coming soon") {
		t.Fatalf("specialist order while coming soon: %d", rec.Code)
	}

	// A business that signed up more than a week ago pays $169 for its first year.
	late := newAccount(t, ctx, pool, "late@example.com")
	late.Role = domain.RoleOwner
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET created_at = now() - interval '10 days' WHERE id = $1`, late.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	if page := do(late, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "Your first year of Standard for $169") || strings.Contains(page, "sign-up price") {
		t.Error("after the first week, the first year is $169")
	}

	if loc := do(shop, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Ann"}}).Header().Get("Location"); loc != "/billing?msg=ordered" {
		t.Fatalf("order: %q", loc)
	}
	page = do(shop, http.MethodGet, "/billing", nil).Body.String()
	if !strings.Contains(page, "$69.00 start fee for your first 12 months") {
		t.Error("waiting order should show the start fee and the year it covers")
	}

	admin := do(staff, http.MethodGet, "/admin/billing", nil).Body.String()
	if !strings.Contains(admin, "First year: collect $69.00 start fee, covers 12 months") {
		t.Error("admin page should say what to collect")
	}
	var orderID int
	if err := pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	activate := "/admin/billing/orders/" + strconv.Itoa(orderID) + "/activate"
	if loc := do(staff, http.MethodPost, activate, url.Values{"periods": {"12"}, "interval": {"month"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/admin/billing?activated=") {
		t.Fatalf("activate: %q", loc)
	}
	sub, err := svc.Subscription(ctx, shop.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sub.Status != domain.SubActive || sub.PaymentMethod != domain.PayInPerson || sub.PaidThrough == nil {
		t.Fatalf("after activation: %+v", sub)
	}
	page = do(shop, http.MethodGet, "/billing", nil).Body.String()
	if strings.Contains(page, "Your first year of Standard for") {
		t.Error("a paid business must not be offered the first year again")
	}
}
