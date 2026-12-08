package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/billing"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The two plans: Standard ($69) and Specialist ($2,000 per location),
// each paid by card or ordered and paid in person, then activated by
// AumKeeper staff.
func TestPlansAndInPersonOrders(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_plans")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	stripe := &fakeStripe{subs: map[string]billing.Subscription{}}
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), stripe, services.BillingConfig{
		PriceID: "price_std", SpecialistPriceID: "price_spec", WebhookSecret: testWebhookSecret,
		BaseURL: "https://app.test", AdminEmails: []string{" Staff@AumKeeper.test "},
	})
	r := render.NewRenderer(loadTemplates(t), false)

	card := newAccount(t, ctx, pool, "card@example.com")
	card.Role = domain.RoleOwner
	shop := newAccount(t, ctx, pool, "shop@example.com")
	shop.Role = domain.RoleOwner
	staff := newAccount(t, ctx, pool, "staff@aumkeeper.test")
	staff.Role = domain.RoleOwner

	mux := http.NewServeMux()
	mux.Handle("/billing", handlers.NewBillingHandler(r, svc))
	mux.Handle("/billing/", handlers.NewBillingHandler(r, svc))
	mux.Handle("/admin/billing", handlers.NewAdminBillingHandler(r, svc))
	mux.Handle("/admin/billing/", handlers.NewAdminBillingHandler(r, svc))
	mux.Handle("/stripe/webhook", handlers.NewStripeWebhookHandler(svc))

	withSub := func(a domain.Account) domain.Account {
		sub, err := svc.Subscription(ctx, a.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *a.Workspace
		ws.Subscription = sub
		a.Workspace = &ws
		return a
	}
	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(withSub(acct), mux).ServeHTTP(rec, req)
		return rec
	}
	subOf := func(a domain.Account) domain.Subscription {
		t.Helper()
		s, err := svc.Subscription(ctx, a.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Both plans are shown, each with card checkout.
	page := do(card, http.MethodGet, "/billing", nil).Body.String()
	for _, want := range []string{"Standard", "$69", "Specialist", "$2,000", "per location", `value="specialist"`, "Place order"} {
		if !strings.Contains(page, want) {
			t.Errorf("billing page missing %q", want)
		}
	}

	// Specialist by card: one Stripe line with a quantity of locations.
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"specialist"}, "locations": {"0"}}).Header().Get("Location"); loc != "/billing?err=locations" {
		t.Errorf("zero locations: %q", loc)
	}
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"specialist"}, "locations": {"3"}}).Header().Get("Location"); loc != "https://checkout.stripe.test/session" {
		t.Fatalf("specialist checkout: %q", loc)
	}
	if p := stripe.checkout[len(stripe.checkout)-1]; p.PriceID != "price_spec" || p.Quantity != 3 {
		t.Errorf("checkout params: %+v", p)
	}
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"standard"}, "locations": {"9"}}).Header().Get("Location"); loc != "https://checkout.stripe.test/session" {
		t.Fatalf("standard checkout: %q", loc)
	}
	if p := stripe.checkout[len(stripe.checkout)-1]; p.PriceID != "price_std" || p.Quantity != 1 {
		t.Errorf("standard is always one location: %+v", p)
	}
	// Stripe's subscription decides the plan and locations.
	sub := billing.Subscription{ID: "sub_spec", Customer: "cus_test", Status: "active"}
	sub.Items.Data = []billing.SubscriptionItem{{Quantity: 3}}
	sub.Items.Data[0].Price.ID = "price_spec"
	stripe.subs["sub_spec"] = sub
	obj, _ := json.Marshal(map[string]string{"subscription": "sub_spec"})
	payload, _ := json.Marshal(map[string]any{"id": "evt_spec", "type": "checkout.session.completed", "data": map[string]json.RawMessage{"object": obj}})
	req := httptest.NewRequest(http.MethodPost, "/stripe/webhook", strings.NewReader(string(payload)))
	req.Header.Set("Stripe-Signature", billing.Sign(payload, testWebhookSecret, time.Now()))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if s := subOf(card); rec.Code != http.StatusOK || s.Status != domain.SubActive || s.Plan != domain.PlanSpecialist || s.Locations != 3 || s.PaymentMethod != domain.PayByCard {
		t.Fatalf("after specialist checkout: %d %+v", rec.Code, s)
	}
	if page := do(card, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "Specialist plan") || !strings.Contains(page, "$6,000.00/month") {
		t.Error("paid page should show the plan, locations and total")
	}

	// Pay in person: order, then AumKeeper staff activate it.
	member := shop
	member.Role = domain.RoleMember
	if loc := do(member, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Ann"}}).Header().Get("Location"); loc != "/billing?err=forbidden" {
		t.Errorf("member order: %q", loc)
	}
	if rec := do(shop, http.MethodPost, "/billing/order", url.Values{"plan": {"specialist"}, "locations": {"2"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter who we should contact.") {
		t.Errorf("order without contact: %d", rec.Code)
	}
	order := url.Values{"plan": {"specialist"}, "locations": {"2"}, "contact_name": {"Ann Lee"}, "contact_phone": {"555-0100"}}
	if loc := do(shop, http.MethodPost, "/billing/order", order).Header().Get("Location"); loc != "/billing?msg=ordered" {
		t.Fatalf("order: %q", loc)
	}
	if loc := do(shop, http.MethodPost, "/billing/order", order).Header().Get("Location"); loc != "/billing?err=pending" {
		t.Errorf("second open order: %q", loc)
	}
	if page := do(shop, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "waiting for payment") || !strings.Contains(page, "$4,000.00") {
		t.Error("billing page should show the waiting order")
	}
	if s := subOf(shop); s.Status != domain.SubTrialing {
		t.Errorf("an order alone must not activate the plan: %s", s.Status)
	}

	// Only AumKeeper staff see the orders page.
	if rec := do(shop, http.MethodGet, "/admin/billing", nil); rec.Code != http.StatusNotFound {
		t.Errorf("customer on admin page: %d", rec.Code)
	}
	adminPage := do(staff, http.MethodGet, "/admin/billing", nil).Body.String()
	if !strings.Contains(adminPage, "shop@example.com") || !strings.Contains(adminPage, "Ann Lee") {
		t.Fatal("admin page should list the order")
	}
	var orderID int
	pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID)
	activate := "/admin/billing/orders/" + strconv.Itoa(orderID) + "/activate"
	if rec := do(shop, http.MethodPost, activate, url.Values{"months": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("customer activating own order: %d", rec.Code)
	}
	if loc := do(staff, http.MethodPost, activate, url.Values{"months": {"0"}}).Header().Get("Location"); loc != "/admin/billing?err=months" {
		t.Errorf("zero months: %q", loc)
	}
	if loc := do(staff, http.MethodPost, activate, url.Values{"months": {"2"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/admin/billing?activated=") {
		t.Fatalf("activate: %q", loc)
	}
	s := subOf(shop)
	// Postgres counts months (and month ends) for the paid-through day.
	monthsFrom := func(day string, months int) time.Time {
		var d time.Time
		pool.QueryRow(ctx, "SELECT ($1::date + make_interval(months => $2))::date", day, months).Scan(&d)
		return d
	}
	today := time.Now().UTC()
	want := monthsFrom(today.AddDate(0, 0, -1).Format("2006-01-02"), 2)
	if s.Status != domain.SubActive || s.Plan != domain.PlanSpecialist || s.Locations != 2 || s.PaymentMethod != domain.PayInPerson ||
		s.PaidThrough == nil || !s.PaidThrough.Equal(want) {
		t.Fatalf("after activation: %+v (want paid through %s)", s, want.Format("2006-01-02"))
	}
	if loc := do(staff, http.MethodPost, activate, url.Values{"months": {"1"}}).Header().Get("Location"); loc != "/admin/billing?err=noorder" {
		t.Errorf("activating twice: %q", loc)
	}
	if page := do(shop, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "paid in person through") {
		t.Error("billing page should show the paid-through day")
	}

	// A renewal adds on to the days already paid for.
	do(shop, http.MethodPost, "/billing/order", order)
	pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID)
	do(staff, http.MethodPost, "/admin/billing/orders/"+strconv.Itoa(orderID)+"/activate", url.Values{"months": {"1"}})
	if renewed := monthsFrom(want.Format("2006-01-02"), 1); !subOf(shop).PaidThrough.Equal(renewed) {
		t.Errorf("renewal paid through %v, want %s", subOf(shop).PaidThrough, renewed.Format("2006-01-02"))
	}

	// After the paid days: past due for 14 days, then ended (read-only).
	pool.Exec(ctx, "UPDATE subscriptions SET paid_through = CURRENT_DATE - 3 WHERE workspace_id = $1", shop.Workspace.ID)
	if s := subOf(shop); s.Status != domain.SubPastDue || !s.CanWrite(time.Now()) {
		t.Errorf("3 days after: %s", s.Status)
	}
	pool.Exec(ctx, "UPDATE subscriptions SET paid_through = CURRENT_DATE - 20 WHERE workspace_id = $1", shop.Workspace.ID)
	if s := subOf(shop); s.Status != domain.SubCanceled || s.CanWrite(time.Now()) {
		t.Errorf("20 days after: %s", s.Status)
	}

	// Cancelling an open order.
	do(card, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Bo"}})
	pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID)
	if loc := do(card, http.MethodPost, "/billing/order/cancel", url.Values{"id": {strconv.Itoa(orderID)}}).Header().Get("Location"); loc != "/billing?msg=cancelled" {
		t.Errorf("cancel order: %q", loc)
	}
}
