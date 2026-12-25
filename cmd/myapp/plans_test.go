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

// The paid plans: Intelligent, stored as standard ($69/month), and
// Specialist ($690/location/week), each paid by card or ordered and paid in person, then activated by
// AumKeeper staff.
func TestPlansAndInPersonOrders(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	// Specialist is coming soon; this test covers it as it will work once launched.
	was := domain.SpecialistComingSoon
	domain.SpecialistComingSoon = false
	t.Cleanup(func() { domain.SpecialistComingSoon = was })
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_plans")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	stripe := &fakeStripe{subs: map[string]billing.Subscription{}, prices: map[string]billing.Price{
		"price_std":  stripePrice("price_std", 6900, "month"),
		"price_spec": stripePrice("price_spec", 69000, "week"),
	}}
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
	for _, want := range []string{"Intelligent", "$69", "Specialist", "$690", "/week per location", `value="specialist"`, "Place order"} {
		if !strings.Contains(page, want) {
			t.Errorf("billing page missing %q", want)
		}
	}
	for query, want := range map[string]string{
		"review=standard&locations=12":  "$69.00/month",
		"review=specialist&locations=3": "$2,070.00/week",
	} {
		body := do(card, http.MethodGet, "/billing?"+query, nil).Body.String()
		if !strings.Contains(body, want) || !strings.Contains(body, "Continue to payment") {
			t.Errorf("missing checkout review for %s", query)
		}
	}
	if stripe.customers != 0 || len(stripe.checkout) != 0 {
		t.Fatal("review created a Stripe customer or session")
	}
	if body := do(card, http.MethodGet, "/billing?review=specialist&locations=3", nil).Body.String(); !strings.Contains(body, `name="quote" value="specialist:3:69000:week"`) {
		t.Fatal("review form did not carry the displayed quote")
	}

	// Specialist by card: one Stripe line with a quantity of locations.
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"specialist"}, "locations": {"0"}}).Header().Get("Location"); loc != "/billing?err=locations" {
		t.Errorf("zero locations: %q", loc)
	}
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"specialist"}, "locations": {"501"}}).Header().Get("Location"); loc != "/billing?err=locations" {
		t.Errorf("too many locations: %q", loc)
	}
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"specialist"}, "locations": {"3"}, "quote": {"specialist:2:69000:week"}}).Header().Get("Location"); !strings.Contains(loc, "review=specialist#checkout-review") {
		t.Errorf("changed quantity must be reviewed: %q", loc)
	}
	specialistCheckout := url.Values{"plan": {"specialist"}, "locations": {"3"}, "quote": {"specialist:3:69000:week"}}
	stripe.prices["price_spec"] = stripePrice("price_spec", 200000, "month")
	if loc := do(card, http.MethodPost, "/billing/checkout", specialistCheckout).Header().Get("Location"); loc != "/billing?err=plan" {
		t.Errorf("old Stripe price: %q", loc)
	}
	if stripe.customers != 0 || len(stripe.checkout) != 0 {
		t.Fatal("invalid price or quantity created a Stripe customer or session")
	}
	stripe.prices["price_spec"] = stripePrice("price_spec", 69000, "week")
	if loc := do(card, http.MethodPost, "/billing/checkout", specialistCheckout).Header().Get("Location"); loc != "https://checkout.stripe.test/session" {
		t.Fatalf("specialist checkout: %q", loc)
	}
	if p := stripe.checkout[len(stripe.checkout)-1]; p.PriceID != "price_spec" || p.Quantity != 3 {
		t.Errorf("checkout params: %+v", p)
	}
	if loc := do(card, http.MethodPost, "/billing/checkout", url.Values{"plan": {"standard"}, "locations": {"9"}, "quote": {"standard:1:6900:month"}}).Header().Get("Location"); loc != "/billing?err=checkout_pending" {
		t.Fatalf("second plan before checkout expires: %q", loc)
	}
	// Stripe's subscription decides the plan and locations.
	sub := billing.Subscription{ID: "sub_spec", Customer: "cus_test", Status: "active"}
	sub.Metadata.WorkspaceID = strconv.Itoa(card.Workspace.ID)
	sub.Items.Data = []billing.SubscriptionItem{{Quantity: 3}}
	sub.Items.Data[0].Price = stripe.prices["price_spec"]
	stripe.subs["sub_spec"] = sub
	deliver := func(eventID, eventType, subscriptionID string) int {
		t.Helper()
		obj, _ := json.Marshal(map[string]string{"id": subscriptionID, "subscription": subscriptionID})
		payload, _ := json.Marshal(map[string]any{"id": eventID, "type": eventType, "data": map[string]json.RawMessage{"object": obj}})
		req := httptest.NewRequest(http.MethodPost, "/stripe/webhook", strings.NewReader(string(payload)))
		req.Header.Set("Stripe-Signature", billing.Sign(payload, testWebhookSecret, time.Now()))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := deliver("evt_spec", "checkout.session.completed", "sub_spec"); code != http.StatusOK {
		t.Fatalf("specialist webhook: %d", code)
	}
	if s := subOf(card); s.Status != domain.SubActive || s.Plan != domain.PlanSpecialist || s.Locations != 3 ||
		s.PaymentMethod != domain.PayByCard || s.Rate.UnitCents != 69000 || s.Rate.Interval != domain.BillingWeek {
		t.Fatalf("after specialist checkout: %+v", s)
	}
	if page := do(card, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "Specialist plan") || !strings.Contains(page, "$2,070.00/week") {
		t.Error("paid page should show the plan, locations and total")
	}
	for _, step := range []struct {
		status    string
		eventType string
		access    domain.Access
	}{
		{domain.SubPastDue, "customer.subscription.updated", domain.AccessGrace},
		{domain.SubActive, "customer.subscription.updated", domain.AccessFull},
		{domain.SubCanceled, "customer.subscription.deleted", domain.AccessFull}, // back to Free (#730)
	} {
		sub.Status = step.status
		stripe.subs["sub_spec"] = sub
		if code := deliver("evt_spec_"+step.status, step.eventType, sub.ID); code != http.StatusOK {
			t.Fatalf("specialist %s: %d", step.status, code)
		}
		if saved := subOf(card); saved.Access(time.Now()) != step.access || saved.Status != step.status || saved.Rate.Interval != domain.BillingWeek {
			t.Fatalf("specialist %s: %+v", step.status, saved)
		}
	}

	legacy := newAccount(t, ctx, pool, "legacy@example.com")
	legacy.Role = domain.RoleOwner
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'specialist', locations = 2,
		unit_price_cents = 200000, stripe_customer_id = 'cus_legacy', stripe_subscription_id = 'sub_legacy' WHERE workspace_id = $1`, legacy.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	legacySub := billing.Subscription{ID: "sub_legacy", Customer: "cus_legacy", Status: "active"}
	legacySub.Items.Data = []billing.SubscriptionItem{{Quantity: 2, Price: stripePrice("price_archived", 200000, "month")}}
	legacySub.Items.Data[0].Price.Active = false
	stripe.subs["sub_legacy"] = legacySub
	if code := deliver("evt_legacy", "customer.subscription.updated", "sub_legacy"); code != http.StatusOK {
		t.Fatalf("legacy specialist webhook: %d", code)
	}
	if s := subOf(legacy); s.Plan != domain.PlanSpecialist || s.Rate != domain.LegacySpecialistRate() {
		t.Fatalf("renewal changed legacy terms: %+v", s)
	}
	if body := do(legacy, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(body, "$4,000.00/month") {
		t.Error("paid page should show the existing monthly terms")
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
	if page := do(shop, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "waiting for payment") || !strings.Contains(page, "$1,380.00/week") {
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
	if loc := do(staff, http.MethodPost, activate, url.Values{"periods": {"0"}, "interval": {"week"}}).Header().Get("Location"); loc != "/admin/billing?err=periods" {
		t.Errorf("zero weeks: %q", loc)
	}
	if loc := do(staff, http.MethodPost, activate, url.Values{"months": {"2"}}).Header().Get("Location"); loc != "/admin/billing?err=noorder" {
		t.Errorf("monthly form activated a weekly order: %q", loc)
	}
	if loc := do(staff, http.MethodPost, activate, url.Values{"periods": {"2"}, "interval": {"week"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/admin/billing?activated=") {
		t.Fatalf("activate: %q", loc)
	}
	s := subOf(shop)
	today, _ := time.Parse(time.DateOnly, time.Now().UTC().Format(time.DateOnly))
	want := today.AddDate(0, 0, 13)
	if s.Status != domain.SubActive || s.Plan != domain.PlanSpecialist || s.Locations != 2 || s.PaymentMethod != domain.PayInPerson ||
		s.PaidThrough == nil || !s.PaidThrough.Equal(want) {
		t.Fatalf("after activation: %+v (want paid through %s)", s, want.Format("2006-01-02"))
	}
	if loc := do(staff, http.MethodPost, activate, url.Values{"periods": {"1"}, "interval": {"week"}}).Header().Get("Location"); loc != "/admin/billing?err=noorder" {
		t.Errorf("activating twice: %q", loc)
	}
	if page := do(shop, http.MethodGet, "/billing", nil).Body.String(); !strings.Contains(page, "paid in person through") {
		t.Error("billing page should show the paid-through day")
	}
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET stripe_customer_id = 'cus_old_shop',
		stripe_subscription_id = 'sub_old_shop' WHERE workspace_id = $1`, shop.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	oldShop := billing.Subscription{ID: "sub_old_shop", Customer: "cus_old_shop", Status: "active"}
	oldShop.Items.Data = []billing.SubscriptionItem{{Quantity: 1, Price: stripe.prices["price_std"]}}
	stripe.subs[oldShop.ID] = oldShop
	if code := deliver("evt_old_shop", "customer.subscription.updated", oldShop.ID); code != http.StatusOK {
		t.Fatalf("late card event: %d", code)
	}
	if current := subOf(shop); current.PaymentMethod != domain.PayInPerson || current.PaidThrough == nil || !current.PaidThrough.Equal(want) {
		t.Fatalf("late card event changed paid-through terms: %+v", current)
	}

	// A renewal adds on to the days already paid for.
	do(shop, http.MethodPost, "/billing/order", order)
	pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID)
	do(staff, http.MethodPost, "/admin/billing/orders/"+strconv.Itoa(orderID)+"/activate", url.Values{"periods": {"1"}, "interval": {"week"}})
	if renewed := want.AddDate(0, 0, 7); !subOf(shop).PaidThrough.Equal(renewed) {
		t.Errorf("renewal paid through %v, want %s", subOf(shop).PaidThrough, renewed.Format("2006-01-02"))
	}

	// Standard renews in calendar months from the existing paid-through date.
	monthEnd := time.Date(today.Year()+1, time.January, 31, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET plan = 'standard', billing_interval = 'month',
		unit_price_cents = 6900, locations = 1, paid_through = $2 WHERE workspace_id = $1`, shop.Workspace.ID, monthEnd); err != nil {
		t.Fatal(err)
	}
	do(shop, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Ann Lee"}})
	if err := pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	if loc := do(staff, http.MethodPost, "/admin/billing/orders/"+strconv.Itoa(orderID)+"/activate",
		url.Values{"months": {"1"}}).Header().Get("Location"); !strings.HasPrefix(loc, "/admin/billing?activated=") {
		t.Fatalf("monthly activation: %q", loc)
	}
	febEnd := time.Date(monthEnd.Year(), time.March, 0, 0, 0, 0, 0, time.UTC)
	if s := subOf(shop); s.PaidThrough == nil || !s.PaidThrough.Equal(febEnd) || s.Rate.Interval != domain.BillingMonth {
		t.Fatalf("monthly renewal: %+v, want paid through %s", s, febEnd.Format(time.DateOnly))
	}

	// After the paid days: past due for 14 days, then ended, which is Free
	// and still writable (#730).
	pool.Exec(ctx, "UPDATE subscriptions SET paid_through = CURRENT_DATE - 3 WHERE workspace_id = $1", shop.Workspace.ID)
	if s := subOf(shop); s.Status != domain.SubPastDue || !s.CanWrite(time.Now()) {
		t.Errorf("3 days after: %s", s.Status)
	}
	pool.Exec(ctx, "UPDATE subscriptions SET paid_through = CURRENT_DATE - 20 WHERE workspace_id = $1", shop.Workspace.ID)
	if s := subOf(shop); s.Status != domain.SubCanceled || !s.CanWrite(time.Now()) {
		t.Errorf("20 days after: %s", s.Status)
	}

	// Cancelling an open order.
	do(card, http.MethodPost, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Bo"}})
	pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE status = 'pending'").Scan(&orderID)
	if loc := do(card, http.MethodPost, "/billing/order/cancel", url.Values{"id": {strconv.Itoa(orderID)}}).Header().Get("Location"); loc != "/billing?msg=cancelled" {
		t.Errorf("cancel order: %q", loc)
	}
}
