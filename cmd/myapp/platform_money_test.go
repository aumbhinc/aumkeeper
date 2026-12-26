package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/aispend"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// AumKeeper's own money is US dollars whatever a business uses (#1343). The
// same Billing page is read before and after the business changes currency:
// the only difference is that its prices say "US$", and no plan,
// subscription, plan order or AI limit changes.
func TestPlanMoneyStaysUSDollars(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_platform_money")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{})
	cfg, err := aispend.ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	guard := &aispend.Guard{Pool: pool, Config: cfg,
		Tier: func(context.Context, domain.Workspace) (domain.Tier, error) { return domain.TierIntelligent, nil }}
	h := handlers.NewBillingHandler(render.NewRenderer(loadTemplates(t), false), svc).
		WithEntitlements(services.NewEntitlementService(repository.NewEntitlementRepository(repos))).
		WithAISpend(guard)

	acct := newAccount(t, ctx, pool, "platform-money@example.test")
	acct.Role = domain.RoleOwner
	if _, err := svc.PlaceOrder(ctx, acct, services.OrderInput{Plan: domain.PlanStandard, Locations: 1, ContactName: "Gita", ContactPhone: "555-0100"}); err != nil {
		t.Fatal(err)
	}
	limit := int64(500)
	if err := guard.SetOwnerCap(ctx, acct.Workspace.ID, acct.User.ID, &limit); err != nil {
		t.Fatal(err)
	}

	page := func(code string) string {
		t.Helper()
		a, ws := acct, *acct.Workspace
		ws.Currency = code
		sub, err := svc.Subscription(ctx, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws.Subscription = sub
		a.Workspace = &ws
		rec := httptest.NewRecorder()
		asAccount(a, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/billing", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("billing page: status %d", rec.Code)
		}
		// The page's scripts are told the business's currency on <html>
		// (#1334); that is the business's money, not AumKeeper's.
		return htmlCurrency.ReplaceAllString(rec.Body.String(), "<html")
	}
	stored := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT concat_ws(E'\n',
			(SELECT jsonb_agg(to_jsonb(s) ORDER BY s.workspace_id)::text FROM subscriptions s),
			(SELECT jsonb_agg(to_jsonb(o) ORDER BY o.id)::text FROM plan_orders o),
			(SELECT jsonb_agg(to_jsonb(l) ORDER BY l.workspace_id)::text FROM ai_spend_limits l),
			(SELECT jsonb_agg(to_jsonb(g) ORDER BY g.workspace_id)::text FROM entitlement_grants g))`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	before, dollars := stored(), page("USD")
	for _, want := range []string{"$69<span>/month", "$69.00/month", "of $5.00 used", "includes up to $15.00 a month", "cap, in dollars"} {
		if !strings.Contains(dollars, want) {
			t.Errorf("US dollar page lacks %q", want)
		}
	}
	if strings.Contains(dollars, "US$") {
		t.Error("a US dollar business is shown US$")
	}

	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	rupees := page("NPR")
	for _, want := range []string{"US$69<span>/month", "US$69.00/month", "of US$5.00 used", "includes up to US$15.00 a month", "cap, in US dollars"} {
		if !strings.Contains(rupees, want) {
			t.Errorf("NPR business page lacks %q", want)
		}
	}
	if strings.Contains(rupees, "Rs ") {
		t.Error("a plan price is shown in rupees")
	}
	if got := strings.NewReplacer("US$", "$", "cap, in US dollars", "cap, in dollars").Replace(rupees); got != dollars {
		t.Error("the currency changed more on the Billing page than the US$ label")
	}
	if after := stored(); after != before {
		t.Errorf("changing the currency changed plan records:\n%s\n%s", before, after)
	}
}

// htmlCurrency is the currency markCurrency puts on <html>.
var htmlCurrency = regexp.MustCompile(`<html(?: data-currency[-a-z]*(?:="[^"]*")?)+`)

// The dashboard's plan banner labels the price for a business that uses
// another currency, and is unchanged for a US dollar business (#1343).
func TestDashboardBannerLabelsUSDollars(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	for code, want := range map[string]string{"USD": "choose Intelligent at $69/month.", "NPR": "choose Intelligent at US$69/month."} {
		rec := httptest.NewRecorder()
		r.OK(rec, "dashboard", &render.RenderData{Account: render.AccountBar{WorkspaceName: "Shop", TrialDaysLeft: 2, Currency: code}})
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s dashboard lacks %q", code, want)
		}
	}
}
