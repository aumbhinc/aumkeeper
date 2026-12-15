package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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

// fakeStripe records calls and serves subscriptions from a map.
type fakeStripe struct {
	customers     int
	checkout      []billing.CheckoutParams
	prices        map[string]billing.Price
	subs          map[string]billing.Subscription
	openCustomers map[string]bool
	failGet       bool
}

func (f *fakeStripe) CreateCustomer(_ context.Context, ws int, email, name string) (string, error) {
	f.customers++
	return "cus_test", nil
}
func (f *fakeStripe) CreateCheckoutSession(_ context.Context, p billing.CheckoutParams) (string, error) {
	f.checkout = append(f.checkout, p)
	return "https://checkout.stripe.test/session", nil
}
func (f *fakeStripe) CreatePortalSession(_ context.Context, customer, returnURL string) (string, error) {
	return "https://billing.stripe.test/portal?c=" + customer, nil
}
func (f *fakeStripe) GetPrice(_ context.Context, id string) (billing.Price, error) {
	p, ok := f.prices[id]
	if !ok {
		return billing.Price{}, &billing.Error{Status: 404, Message: "no such price"}
	}
	return p, nil
}

func (f *fakeStripe) HasOpenSubscription(_ context.Context, customer string) (bool, error) {
	return f.openCustomers[customer], nil
}

func stripePrice(id string, cents int, interval string) billing.Price {
	return billing.Price{ID: id, Active: true, Currency: "usd", UnitAmount: cents, BillingScheme: "per_unit",
		Recurring: &billing.PriceRecurrence{Interval: interval, IntervalCount: 1, UsageType: "licensed"}}
}

func (f *fakeStripe) GetSubscription(_ context.Context, id string) (billing.Subscription, error) {
	if f.failGet {
		return billing.Subscription{}, errors.New("stripe down")
	}
	s, ok := f.subs[id]
	if !ok {
		return billing.Subscription{}, &billing.Error{Status: 404, Message: "no such subscription"}
	}
	return s, nil
}

const testWebhookSecret = "whsec_test"

// Trial -> checkout -> paid -> payment fails -> canceled, driven by signed
// webhooks, with duplicates, retries and forged requests.
func TestStripeBillingFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_billing")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	stripe := &fakeStripe{subs: map[string]billing.Subscription{}, prices: map[string]billing.Price{
		"price_test": stripePrice("price_test", 6900, "month"),
	}, openCustomers: map[string]bool{}}
	billingSvc := services.NewBillingService(repository.NewSubscriptionRepository(repos), stripe, services.BillingConfig{
		PriceID: "price_test", WebhookSecret: testWebhookSecret, BaseURL: "https://app.test/",
	})
	r := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	neighbor := newAccount(t, ctx, pool, "neighbor@example.com")
	standardSubscription := func(id, status string) billing.Subscription {
		s := billing.Subscription{ID: id, Customer: "cus_test", Status: status}
		s.Metadata.WorkspaceID = strconv.Itoa(owner.Workspace.ID)
		s.Items.Data = []billing.SubscriptionItem{{Price: stripe.prices["price_test"], Quantity: 1}}
		return s
	}

	// Load the workspace's subscription the way the session lookup does.
	withSub := func(a domain.Account) domain.Account {
		sub, err := billingSvc.Subscription(ctx, a.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *a.Workspace
		ws.Subscription = sub
		a.Workspace = &ws
		return a
	}

	mux := http.NewServeMux()
	bh := handlers.NewBillingHandler(r, billingSvc)
	mux.Handle("/billing", bh)
	mux.Handle("/billing/", bh)
	mux.Handle("/stripe/webhook", handlers.NewStripeWebhookHandler(billingSvc))

	do := func(acct domain.Account, method, target string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		if method == http.MethodPost && target == "/billing/checkout" {
			req = httptest.NewRequest(method, target, strings.NewReader("quote=standard%3A1%3A6900%3Amonth"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(withSub(acct), mux).ServeHTTP(rec, req)
		return rec
	}
	webhook := func(id, typ string, object map[string]string, sig string) int {
		t.Helper()
		obj, _ := json.Marshal(object)
		payload, _ := json.Marshal(map[string]any{"id": id, "type": typ, "data": map[string]json.RawMessage{"object": obj}})
		if sig == "" {
			sig = billing.Sign(payload, testWebhookSecret, time.Now())
		}
		req := httptest.NewRequest(http.MethodPost, "/stripe/webhook", strings.NewReader(string(payload)))
		req.Header.Set("Stripe-Signature", sig)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	status := func() (st, plan, sub string) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT status, plan, COALESCE(stripe_subscription_id, '') FROM subscriptions WHERE workspace_id = $1", owner.Workspace.ID).Scan(&st, &plan, &sub); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Trial: the page offers Subscribe to the owner only.
	page := do(owner, http.MethodGet, "/billing").Body.String()
	if !strings.Contains(page, "Free trial") || !strings.Contains(page, `name="review" value="standard"`) {
		t.Fatal("trial page should offer checkout")
	}
	if strings.Contains(do(member, http.MethodGet, "/billing").Body.String(), `name="review" value="standard"`) {
		t.Error("members must not see Subscribe")
	}
	if loc := do(member, http.MethodPost, "/billing/checkout").Header().Get("Location"); loc != "/billing?err=forbidden" {
		t.Errorf("member checkout: %q", loc)
	}

	// Checkout creates the Stripe customer once and goes to Stripe.
	for i := 0; i < 2; i++ {
		if loc := do(owner, http.MethodPost, "/billing/checkout").Header().Get("Location"); loc != "https://checkout.stripe.test/session" {
			t.Fatalf("checkout: %q", loc)
		}
	}
	if stripe.customers != 1 {
		t.Errorf("customer created %d times", stripe.customers)
	}
	p := stripe.checkout[0]
	if p.CustomerID != "cus_test" || p.PriceID != "price_test" || p.WorkspaceID != owner.Workspace.ID ||
		p.SuccessURL != "https://app.test/billing?msg=thanks" || p.CancelURL != "https://app.test/billing" {
		t.Errorf("checkout params: %+v", p)
	}
	if p.IdempotencyKey == "" || p.IdempotencyKey != stripe.checkout[1].IdempotencyKey ||
		p.ExpiresAt.IsZero() || p.ExpiresAt != stripe.checkout[1].ExpiresAt {
		t.Fatal("repeat checkout did not reuse the provider request")
	}
	stripe.openCustomers["cus_test"] = true
	if loc := do(owner, http.MethodPost, "/billing/checkout").Header().Get("Location"); !strings.HasPrefix(loc, "https://billing.stripe.test/portal") || len(stripe.checkout) != 2 {
		t.Fatalf("checkout before the webhook arrived: %s", loc)
	}
	delete(stripe.openCustomers, "cus_test")

	// Forged or unsigned webhooks are rejected and change nothing.
	stripe.subs["sub_1"] = standardSubscription("sub_1", "active")
	if code := webhook("evt_forged", "checkout.session.completed", map[string]string{"subscription": "sub_1"}, "t=1,v1=00"); code != http.StatusBadRequest {
		t.Errorf("forged webhook: %d", code)
	}
	if st, _, _ := status(); st != "trialing" {
		t.Fatalf("forged webhook changed status to %s", st)
	}

	for _, tc := range []struct {
		name   string
		update func(*billing.Subscription)
	}{
		{"unknown price", func(s *billing.Subscription) { s.Items.Data[0].Price.ID = "price_other" }},
		{"mismatched amount", func(s *billing.Subscription) { s.Items.Data[0].Price.UnitAmount = 1 }},
		{"mismatched quantity", func(s *billing.Subscription) { s.Items.Data[0].Quantity = 2 }},
		{"other workspace", func(s *billing.Subscription) { s.Metadata.WorkspaceID = strconv.Itoa(neighbor.Workspace.ID) }},
		{"no workspace", func(s *billing.Subscription) { s.Metadata.WorkspaceID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := standardSubscription("sub_1", "active")
			tc.update(&sub)
			stripe.subs["sub_1"] = sub
			code := webhook("evt_rejected_"+tc.name, "customer.subscription.created", map[string]string{"id": "sub_1"}, "")
			if local, err := billingSvc.Subscription(ctx, owner.Workspace.ID); code != http.StatusOK || err != nil ||
				local.Status != domain.SubTrialing || local.StripeSubscriptionID != "" {
				t.Fatalf("unverified event touched owner subscription: %d %+v %v", code, local, err)
			}
		})
	}
	stripe.subs["sub_1"] = standardSubscription("sub_1", "active")
	if code := webhook("evt_merchant", "checkout.session.completed", map[string]string{"subscription": "sub_1", "mode": "payment"}, ""); code != http.StatusOK {
		t.Fatalf("merchant checkout event: %d", code)
	}
	for _, a := range []domain.Account{owner, neighbor} {
		if sub, err := billingSvc.Subscription(ctx, a.Workspace.ID); err != nil || sub.Status != domain.SubTrialing || sub.StripeSubscriptionID != "" {
			t.Fatalf("unrelated checkout changed workspace %d: %+v %v", a.Workspace.ID, sub, err)
		}
	}

	trial := standardSubscription("sub_1", "trialing")
	trial.TrialEnd = time.Now().Add(48 * time.Hour).Unix()
	stripe.subs["sub_1"] = trial
	if code := webhook("evt_trial", "customer.subscription.created", map[string]string{"id": "sub_1"}, ""); code != http.StatusOK {
		t.Fatalf("trial webhook: %d", code)
	}
	if local, err := billingSvc.Subscription(ctx, owner.Workspace.ID); err != nil || local.Status != domain.SubTrialing ||
		local.TrialEndsAt.Unix() != trial.TrialEnd || !local.CanWrite(time.Now()) {
		t.Fatalf("provider trial: %+v %v", local, err)
	}
	trialPage := do(owner, http.MethodGet, "/billing").Body.String()
	if !strings.Contains(trialPage, "Manage billing") || strings.Contains(trialPage, `name="review" value="standard"`) {
		t.Fatal("provider trial should offer the portal")
	}

	stripe.subs["sub_1"] = standardSubscription("sub_1", "active")
	// If Stripe can't be reached, the webhook fails (Stripe retries) and
	// the retry is applied.
	stripe.failGet = true
	if code := webhook("evt_1", "checkout.session.completed", map[string]string{"subscription": "sub_1"}, ""); code != http.StatusInternalServerError {
		t.Errorf("webhook while stripe down: %d", code)
	}
	stripe.failGet = false
	if code := webhook("evt_1", "checkout.session.completed", map[string]string{"subscription": "sub_1"}, ""); code != http.StatusOK {
		t.Fatalf("webhook retry: %d", code)
	}
	if st, plan, sub := status(); st != "active" || plan != "standard" || sub != "sub_1" {
		t.Fatalf("after checkout: %s %s %s", st, plan, sub)
	}
	page = do(owner, http.MethodGet, "/billing").Body.String()
	if !strings.Contains(page, "Active") || !strings.Contains(page, `action="/billing/portal"`) {
		t.Error("paid page should offer the portal")
	}
	// Checkout when already paying goes to the portal instead.
	if loc := do(owner, http.MethodPost, "/billing/checkout").Header().Get("Location"); !strings.HasPrefix(loc, "https://billing.stripe.test/portal") {
		t.Errorf("checkout while paid: %q", loc)
	}

	// A payment fails: past due, still writable.
	stripe.subs["sub_1"] = standardSubscription("sub_1", "past_due")
	webhook("evt_2", "customer.subscription.updated", map[string]string{"id": "sub_1"}, "")
	if st, _, _ := status(); st != "past_due" {
		t.Fatalf("after failed payment: %s", st)
	}

	// A duplicate of an old event is ignored, even though Stripe's state
	// would now say otherwise.
	stripe.subs["sub_1"] = standardSubscription("sub_1", "active")
	webhook("evt_2", "customer.subscription.updated", map[string]string{"id": "sub_1"}, "")
	if st, _, _ := status(); st != "past_due" {
		t.Fatalf("duplicate event was applied again: %s", st)
	}
	stripe.subs["sub_duplicate"] = standardSubscription("sub_duplicate", "active")
	if code := webhook("evt_duplicate_sub", "customer.subscription.created", map[string]string{"id": "sub_duplicate"}, ""); code != http.StatusOK {
		t.Fatalf("duplicate subscription event: %d", code)
	}
	if st, _, id := status(); st != domain.SubPastDue || id != "sub_1" {
		t.Fatalf("duplicate replaced current subscription: %s %s", st, id)
	}

	// An old, different subscription ending does not cancel this one.
	stripe.subs["sub_old"] = standardSubscription("sub_old", "canceled")
	if code := webhook("evt_3", "customer.subscription.deleted", map[string]string{"id": "sub_old"}, ""); code != http.StatusOK {
		t.Errorf("old sub deleted: %d", code)
	}
	if st, _, sub := status(); st != "past_due" || sub != "sub_1" {
		t.Fatalf("old subscription canceled the current one: %s %s", st, sub)
	}
	if code := webhook("evt_renewal", "customer.subscription.updated", map[string]string{"id": "sub_1"}, ""); code != http.StatusOK {
		t.Fatalf("renewal webhook: %d", code)
	}
	if st, _, _ := status(); st != domain.SubActive {
		t.Fatalf("after payment recovery: %s", st)
	}

	// Canceled: back to Free (still writable, #730), and Subscribe is
	// offered again.
	stripe.subs["sub_1"] = standardSubscription("sub_1", "canceled")
	webhook("evt_4", "customer.subscription.deleted", map[string]string{"id": "sub_1"}, "")
	if st, _, _ := status(); st != "canceled" {
		t.Fatalf("after cancel: %s", st)
	}
	if sub, err := billingSvc.Subscription(ctx, owner.Workspace.ID); err != nil || !sub.CanWrite(time.Now()) {
		t.Fatalf("canceled workspace should be on Free and writable: %+v %v", sub, err)
	}
	if !strings.Contains(do(owner, http.MethodGet, "/billing").Body.String(), `name="review" value="standard"`) {
		t.Error("ended plan should offer Subscribe again")
	}

	// Events we don't use are accepted and ignored.
	if code := webhook("evt_5", "invoice.paid", map[string]string{"id": "in_1"}, ""); code != http.StatusOK {
		t.Errorf("unused event: %d", code)
	}
	if loc := do(owner, http.MethodPost, "/billing/checkout").Header().Get("Location"); loc != "https://checkout.stripe.test/session" ||
		stripe.checkout[len(stripe.checkout)-1].IdempotencyKey == p.IdempotencyKey {
		t.Fatalf("checkout after cancellation reused prior checkout: %s", loc)
	}
}

// With an ended trial the workspace is on Free (#730): saving still works,
// and subscribing is still offered.
func TestEndedTrialCanStillSubscribe(t *testing.T) {
	ended := domain.Account{
		Role: domain.RoleOwner,
		Workspace: &domain.Workspace{ID: 1, Subscription: domain.Subscription{
			Status: domain.SubTrialing, TrialEndsAt: time.Now().Add(-time.Hour),
		}},
	}
	svc := services.NewBillingService(nil, nil, services.BillingConfig{}) // checkout disabled
	r := render.NewRenderer(loadTemplates(t), false)

	saved := false
	writable := asAccount(ended, handlers.RequireWritable(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saved = true
	})))
	rec := httptest.NewRecorder()
	writable.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/addstaff", nil))
	if !saved || rec.Header().Get("Location") == "/dashboard?plan=ended" {
		t.Fatalf("save on Free was blocked: %q", rec.Header().Get("Location"))
	}

	// Checkout is disabled here, so the billing handler explains that.
	rec = httptest.NewRecorder()
	asAccount(ended, handlers.NewBillingHandler(r, svc)).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/billing/checkout", nil))
	if loc := rec.Header().Get("Location"); loc != "/billing?err=disabled" {
		t.Fatalf("checkout with ended trial: %q", loc)
	}
}
