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

// Launch without Stripe: a new business sees Intelligent at $69 a month
// with no first-year offer (retired 16 Dec 2026, #690), orders it to pay in
// person, and AumKeeper staff activate one month. Specialist is shown as
// coming soon and can't be ordered.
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
	if !strings.Contains(page, "Coming soon") {
		t.Error("billing page should show Specialist as coming soon")
	}
	for _, gone := range []string{"first year", "$169", "start fee", "Order your first year"} {
		if strings.Contains(page, gone) {
			t.Errorf("billing page still offers the retired launch offer: %q", gone)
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

	if loc := do(shop, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Ann"}}).Header().Get("Location"); loc != "/billing?msg=ordered" {
		t.Fatalf("order: %q", loc)
	}
	var orderID int
	var launch bool
	var fee int
	if err := pool.QueryRow(ctx, "SELECT id, launch_offer, start_fee_cents FROM plan_orders WHERE status = 'pending'").Scan(&orderID, &launch, &fee); err != nil {
		t.Fatal(err)
	}
	if launch || fee != 0 {
		t.Fatalf("new order used the retired launch offer: launch=%v fee=%d", launch, fee)
	}
	page = do(shop, http.MethodGet, "/billing", nil).Body.String()
	if !strings.Contains(page, "$69.00/month") || strings.Contains(page, "start fee") {
		t.Error("waiting order should show $69.00/month")
	}
	admin := do(staff, http.MethodGet, "/admin/billing", nil).Body.String()
	if !strings.Contains(admin, "$69.00/month") || strings.Contains(admin, "First year: collect") {
		t.Error("admin page should say to collect $69.00/month")
	}
	activate := "/admin/billing/orders/" + strconv.Itoa(orderID) + "/activate"
	if loc := do(staff, http.MethodPost, activate, url.Values{"periods": {"1"}, "interval": {"month"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/admin/billing?activated=") {
		t.Fatalf("activate: %q", loc)
	}
	sub, err := svc.Subscription(ctx, shop.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sub.Status != domain.SubActive || sub.PaymentMethod != domain.PayInPerson || sub.PaidThrough == nil {
		t.Fatalf("after activation: %+v", sub)
	}
	var months int
	if err := pool.QueryRow(ctx, "SELECT COALESCE(months_paid, 0) FROM plan_orders WHERE id = $1", orderID).Scan(&months); err != nil {
		t.Fatal(err)
	}
	if months != 1 {
		t.Errorf("months paid = %d, want 1", months)
	}
}
