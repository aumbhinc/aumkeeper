package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type failingEntitlements struct{}

func (failingEntitlements) For(context.Context, domain.Workspace) (domain.Entitlement, error) {
	return domain.Entitlement{}, errors.New("database unavailable")
}

// The Billing page tells a business what it has now (#730, #731): Free with
// the complimentary first month of Intelligent, the days left and the end
// date; then Free, forever. It reads the same entitlement the server
// enforces, one business never sees another's month, a paid plan and early
// access keep their own wording, and looking at the page changes nothing.
func TestBillingPageShowsIntelligentFirstMonth(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_billing_intro")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{})
	grants := repository.NewEntitlementRepository(repos)
	r := render.NewRenderer(loadTemplates(t), false)
	withMonth := handlers.NewBillingHandler(r, svc).WithEntitlements(services.NewEntitlementService(grants))

	page := func(h http.Handler, acct domain.Account) string {
		t.Helper()
		sub, err := svc.Subscription(ctx, acct.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *acct.Workspace
		ws.Subscription = sub
		acct.Workspace = &ws
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/billing", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("billing page: status %d", rec.Code)
		}
		return rec.Body.String()
	}
	const (
		month   = "first month of Intelligent is included"
		forever = "on Free, forever"
		trial   = "on a free trial"
	)
	check := func(name, body string, want, not []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: page should say %q", name, w)
			}
		}
		for _, n := range not {
			if strings.Contains(body, n) {
				t.Errorf("%s: page should not say %q", name, n)
			}
		}
	}

	shop := newAccount(t, ctx, pool, "intro-shop@example.test")
	shop.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "intro-other@example.test")
	other.Role = domain.RoleOwner

	// A new business: Free, the month included, how long is left and when
	// it ends, the catalog price, and no card or automatic charge.
	g, err := grants.IntroGrant(ctx, shop.Workspace.ID)
	if err != nil || g.EndsAt.IsZero() {
		t.Fatalf("new business has no grant: %+v %v", g, err)
	}
	days := domain.Entitlement{Source: domain.SourceIntro, IntroEndsAt: g.EndsAt}.IntroDaysLeft(time.Now())
	if days < 28 || days > 31 {
		t.Fatalf("a new month has %d days left", days)
	}
	check("first month", page(withMonth, shop), []string{
		"Free · Intelligent included", month,
		fmt.Sprintf("%d days left (ends %s)", days, g.EndsAt.UTC().Format("Jan 2, 2006")),
		"unless you choose Intelligent at $69/month",
		"No card is needed and nothing is charged automatically",
	}, []string{trial, forever, "Free trial"})

	// The last hours count as one day, in the singular.
	if _, err := pool.Exec(ctx, `UPDATE entitlement_grants SET ends_at = NOW() + INTERVAL '20 hours' WHERE workspace_id = $1`, shop.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	check("last day", page(withMonth, shop), []string{month, "1 day left (ends "}, []string{"1 days left", forever})

	// Another business past its month is on Free; the first one's month is
	// not shown to it, and its own state does not change the first one's.
	if _, err := pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second' WHERE workspace_id = $1`, other.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	check("other business after its month", page(withMonth, other),
		[]string{forever, "You can choose Intelligent at $69/month any time"},
		[]string{month, "days left", "day left", trial, "Free trial", "Free · Intelligent included"})
	check("first business beside it", page(withMonth, shop), []string{month}, []string{forever})

	// Without the entitlement the old trial wording stays while the trial
	// runs, and an ended trial reads as Free rather than "0 days left".
	plain := handlers.NewBillingHandler(r, svc)
	check("trial, no entitlement", page(plain, other), []string{trial, "Free trial"}, []string{month, forever})
	check("entitlement lookup failed", page(handlers.NewBillingHandler(r, svc).WithEntitlements(failingEntitlements{}), shop),
		[]string{trial}, []string{month, forever})
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 minute' WHERE workspace_id = $1`, other.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	check("ended trial, no entitlement", page(plain, other), []string{forever}, []string{trial, "0 days left", month})

	// Early access keeps its own wording: nothing runs out while it is on.
	early := func() string {
		domain.EarlyAccess = true
		defer func() { domain.EarlyAccess = false }()
		return page(withMonth, shop)
	}()
	check("early access", early, []string{"free during early access"}, []string{month, "day left", forever, "$69"})

	// Looking at the page charged and changed nothing.
	var status, plan, customer string
	var orders int
	pool.QueryRow(ctx, `SELECT status, plan, COALESCE(stripe_customer_id, '') FROM subscriptions WHERE workspace_id = $1`, shop.Workspace.ID).Scan(&status, &plan, &customer)
	pool.QueryRow(ctx, `SELECT count(*) FROM plan_orders`).Scan(&orders)
	if status != domain.SubTrialing || plan != "trial" || customer != "" || orders != 0 {
		t.Fatalf("viewing billing changed something: status=%s plan=%s customer=%q orders=%d", status, plan, customer, orders)
	}

	// A paid plan is shown as the plan, not as the complimentary month.
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'standard' WHERE workspace_id = $1`, shop.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	check("paid plan", page(withMonth, shop), []string{"Active", "Intelligent plan"}, []string{month, forever, trial})
}
