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

// Launch without Stripe: a trial business sees the launch offer, orders
// Standard to pay in person, and AumKeeper staff activate a year for the
// $69 start fee.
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
	for _, want := range []string{"Launch offer: your first year for $69", "100 spots left", "Claim the launch offer"} {
		if !strings.Contains(page, want) {
			t.Errorf("billing page missing %q", want)
		}
	}
	if strings.Contains(page, "Review card checkout") {
		t.Error("card checkout must not show without Stripe")
	}

	if loc := do(shop, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Ann"}}).Header().Get("Location"); loc != "/billing?msg=ordered" {
		t.Fatalf("order: %q", loc)
	}
	page = do(shop, http.MethodGet, "/billing", nil).Body.String()
	if !strings.Contains(page, "$69.00 start fee for your first 12 months (launch offer)") {
		t.Error("waiting order should show the start fee and the year it covers")
	}

	admin := do(staff, http.MethodGet, "/admin/billing", nil).Body.String()
	if !strings.Contains(admin, "Launch offer: collect $69.00 start fee, covers 12 months") {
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
	if strings.Contains(page, "Launch offer: your first year") {
		t.Error("a paid business must not be offered the launch offer again")
	}
}
