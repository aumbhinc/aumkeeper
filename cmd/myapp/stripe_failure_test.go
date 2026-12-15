package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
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

// stalledStripe is a Stripe API whose chosen endpoints accept requests and
// never answer them.
type stalledStripe struct {
	mu           sync.Mutex
	stalled      string // path prefix that hangs; "" for none
	workspaceID  int
	checkoutKeys []string
}

func (s *stalledStripe) stall(prefix string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stalled = prefix
}

func (s *stalledStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body) // lets the server notice the client leaving
	s.mu.Lock()
	hang := s.stalled != "" && strings.HasPrefix(r.URL.Path, s.stalled)
	if r.URL.Path == "/v1/checkout/sessions" {
		s.checkoutKeys = append(s.checkoutKeys, r.Header.Get("Idempotency-Key"))
	}
	ws := s.workspaceID
	s.mu.Unlock()
	if hang {
		<-r.Context().Done()
		return
	}
	price := stripePrice("price_test", 6900, "month")
	var reply any
	switch r.URL.Path {
	case "/v1/prices/price_test":
		reply = price
	case "/v1/customers":
		reply = map[string]string{"id": "cus_test"}
	case "/v1/subscriptions":
		reply = map[string]any{"data": []any{}, "has_more": false}
	case "/v1/subscriptions/sub_1":
		sub := billing.Subscription{ID: "sub_1", Customer: "cus_test", Status: "active"}
		sub.Metadata.WorkspaceID = strconv.Itoa(ws)
		sub.Items.Data = []billing.SubscriptionItem{{Price: price, Quantity: 1}}
		reply = sub
	case "/v1/checkout/sessions":
		reply = map[string]string{"url": "https://checkout.stripe.test/session"}
	case "/v1/billing_portal/sessions":
		reply = map[string]string{"url": "https://billing.stripe.test/portal"}
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(reply)
}

// Failure drill (#190): when Stripe hangs, customers still get an answer
// before the server's write deadline, and trying again later works.
func TestStripeDownDrill(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	if stripeBudget >= writeTimeout {
		t.Fatalf("stripe budget %s leaves no time to answer within %s", stripeBudget, writeTimeout)
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stripe_down")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner

	fake := &stalledStripe{workspaceID: owner.Workspace.ID}
	provider := httptest.NewServer(fake)
	t.Cleanup(provider.Close)
	client := billing.NewClient("sk_test")
	client.BaseURL = provider.URL

	svc := services.NewBillingService(repository.NewSubscriptionRepository(repository.New(pool)), client, services.BillingConfig{
		PriceID: "price_test", WebhookSecret: testWebhookSecret, BaseURL: "https://app.test",
	})

	// The real server's limits, scaled down to keep the drill quick. The
	// budget must also fit a normal request's Postgres writes under -race
	// on a busy runner: 1s made the recovery webhook flaky (#723).
	const budget, deadline = 2 * time.Second, 4 * time.Second
	mux := http.NewServeMux()
	bh := withDeadline(budget, handlers.NewBillingHandler(render.NewRenderer(loadTemplates(t), false), svc))
	mux.Handle("/billing", asAccount(owner, bh))
	mux.Handle("/billing/", asAccount(owner, bh))
	mux.Handle("/stripe/webhook", withDeadline(budget, handlers.NewStripeWebhookHandler(svc)))
	app := httptest.NewUnstartedServer(mux)
	app.Config.WriteTimeout = deadline
	app.Start()
	t.Cleanup(app.Close)

	browser := app.Client()
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	send := func(req *http.Request) (int, string) {
		t.Helper()
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatalf("%s %s got no answer: %v", req.Method, req.URL.Path, err)
		}
		defer resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
	post := func(path string) string {
		t.Helper()
		form := url.Values{"plan": {"standard"}, "quote": {"standard:1:6900:month"}}
		req, _ := http.NewRequest(http.MethodPost, app.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_, location := send(req)
		return location
	}
	webhook := func() int {
		t.Helper()
		payload := fmt.Appendf(nil, `{"id":"evt_1","type":"customer.subscription.updated","data":{"object":{"id":%q}}}`, "sub_1")
		req, _ := http.NewRequest(http.MethodPost, app.URL+"/stripe/webhook", strings.NewReader(string(payload)))
		req.Header.Set("Stripe-Signature", billing.Sign(payload, testWebhookSecret, time.Now()))
		code, _ := send(req)
		return code
	}

	// Stripe is entirely unreachable: checkout explains, and /billing loads.
	fake.stall("/v1/")
	if loc := post("/billing/checkout"); loc != "/billing?err=stripe" {
		t.Fatalf("checkout during outage: %q", loc)
	}
	page, _ := http.NewRequest(http.MethodGet, app.URL+"/billing", nil)
	if code, _ := send(page); code != http.StatusOK {
		t.Fatalf("billing page during outage: %d", code)
	}

	// Only the last call of checkout hangs; the retry reuses its
	// idempotency key, so Stripe cannot open two checkouts.
	fake.stall("/v1/checkout/")
	if loc := post("/billing/checkout"); loc != "/billing?err=stripe" {
		t.Fatalf("checkout with stalled session: %q", loc)
	}
	fake.stall("")
	if loc := post("/billing/checkout"); loc != "https://checkout.stripe.test/session" {
		t.Fatalf("checkout after recovery: %q", loc)
	}
	fake.mu.Lock()
	keys := append([]string(nil), fake.checkoutKeys...)
	fake.mu.Unlock()
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("retry did not reuse the idempotency key: %q", keys)
	}

	fake.stall("/v1/billing_portal/")
	if loc := post("/billing/portal"); loc != "/billing?err=stripe" {
		t.Fatalf("portal during outage: %q", loc)
	}

	// A webhook that cannot be checked with Stripe asks for a retry and is
	// not recorded as handled, so the retry still activates the plan.
	fake.stall("/v1/subscriptions/")
	if code := webhook(); code != http.StatusInternalServerError {
		t.Fatalf("webhook during outage: %d", code)
	}
	fake.stall("")
	if code := webhook(); code != http.StatusOK {
		t.Fatalf("webhook retry: %d", code)
	}
	if sub, err := svc.Subscription(ctx, owner.Workspace.ID); err != nil || sub.Status != domain.SubActive {
		t.Fatalf("after retry: %+v %v", sub, err)
	}
}
