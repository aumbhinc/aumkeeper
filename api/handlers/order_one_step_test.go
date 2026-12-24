package handlers

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// planOrderRepo keeps one open plan order per workspace in memory; every
// method these tests don't expect panics if used.
type planOrderRepo struct {
	repository.SubscriptionRepository
	orders map[int]domain.PlanOrder
}

func (r *planOrderRepo) Get(context.Context, int) (domain.Subscription, error) {
	return onTrial(20), nil
}

func (r *planOrderRepo) PendingOrder(_ context.Context, workspaceID int) (domain.PlanOrder, error) {
	o, ok := r.orders[workspaceID]
	if !ok {
		return domain.PlanOrder{}, repository.ErrNotFound
	}
	return o, nil
}

func (r *planOrderRepo) CreateOrder(_ context.Context, o domain.PlanOrder) (domain.PlanOrder, error) {
	if _, ok := r.orders[o.WorkspaceID]; ok {
		return domain.PlanOrder{}, repository.ErrOrderPending
	}
	o.ID, o.Status, o.CreatedAt = len(r.orders)+1, domain.OrderPending, time.Now()
	r.orders[o.WorkspaceID] = o
	return o, nil
}

// onTrial is a trial with the given whole days left.
func onTrial(days int) domain.Subscription {
	return domain.Subscription{Status: domain.SubTrialing, Plan: "trial",
		TrialEndsAt: time.Now().Add(time.Duration(days)*24*time.Hour - time.Hour)}
}

func planOrderAccount(workspaceID int, role string, trialDays int) domain.Account {
	return domain.Account{User: domain.User{ID: workspaceID * 10, Email: role + "@example.test"}, Role: role,
		Workspace: &domain.Workspace{ID: workspaceID, Name: "Corner Market", Subscription: onTrial(trialDays)}}
}

func planOrderRenderer(t *testing.T) *render.Renderer {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	return render.NewRenderer(tpl, false)
}

func setEarlyAccess(t *testing.T, on bool) {
	t.Helper()
	was := domain.EarlyAccess
	domain.EarlyAccess = on
	t.Cleanup(func() { domain.EarlyAccess = was })
}

// sendPlanOrder sends a request as acct; a non-nil form is posted.
func sendPlanOrder(h http.Handler, acct domain.Account, target string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if form != nil {
		req = httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec
}

// planBanners renders the dashboard with each plan banner that offers a
// plan. The values are filled in by hand: no subscription status sets
// PlanEnded any more, and early access sets none of them.
func planBanners(t *testing.T, r *render.Renderer) map[string]string {
	t.Helper()
	pages := map[string]string{}
	for tag, bar := range map[string]render.AccountBar{
		`<a class="btn primary" href="/billing%s">See plans</a>`: {PlanEnded: true},
		`<a class="banner warn" href="/billing%s">`:              {TrialDaysLeft: 2},
		`<a class="banner trial-info" href="/billing%s">`:        {TrialDaysLeft: 20},
	} {
		rec := httptest.NewRecorder()
		r.OK(rec, "dashboard", &render.RenderData{Account: bar})
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard %+v: status %d", bar, rec.Code)
		}
		pages[tag] = rec.Body.String()
	}
	return pages
}

// With plans on, the dashboard's plan banners open the order form, not the
// top of the Billing page (#1091).
func TestDashboardPlanLinksOpenTheOrderForm(t *testing.T) {
	setEarlyAccess(t, false)
	r := planOrderRenderer(t)
	for tag, body := range planBanners(t, r) {
		if want := strings.Replace(tag, "%s", "#order", 1); !strings.Contains(body, want) {
			t.Errorf("dashboard is missing %s", want)
		}
	}
	// The same through the handler, from a real trial.
	for days, want := range map[int]string{
		2:  `<a class="banner warn" href="/billing#order">`,
		20: `<a class="banner trial-info" href="/billing#order">`,
	} {
		rec := sendPlanOrder(NewDashboardHandler(r), planOrderAccount(3, domain.RoleOwner, days), "/dashboard", nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%d days left: status %d, or missing %s", days, rec.Code, want)
		}
	}
}

// The form at #order starts on Intelligent for one location, and one POST
// places a pending order for the signed-in owner's business only.
func TestOrderIntelligentInOneForm(t *testing.T) {
	setEarlyAccess(t, false)
	// With Specialist on sale too, the form has two plans and a locations
	// field, so the starting choice matters.
	soon := domain.SpecialistComingSoon
	domain.SpecialistComingSoon = false
	t.Cleanup(func() { domain.SpecialistComingSoon = soon })

	repo := &planOrderRepo{orders: map[int]domain.PlanOrder{}}
	// No Stripe client: nothing can be charged.
	h := NewBillingHandler(planOrderRenderer(t), services.NewBillingService(repo, nil, services.BillingConfig{}))
	owner, other := planOrderAccount(3, domain.RoleOwner, 20), planOrderAccount(4, domain.RoleOwner, 20)
	const section = `<section class="card" id="order">`

	page := sendPlanOrder(h, owner, "/billing", nil)
	_, form, found := strings.Cut(page.Body.String(), section)
	if page.Code != http.StatusOK || !found {
		t.Fatalf("billing page: status %d, order form found: %v", page.Code, found)
	}
	form, _, _ = strings.Cut(form, "</form>")
	for _, want := range []string{
		`action="/billing/order"`,
		`<option value="standard" selected>Intelligent`,
		`<option value="specialist">Specialist`,
		`name="locations" type="number" min="1" max="500" value="1"`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("order form is missing %s", want)
		}
	}

	// What the form sends untouched but for the contact name. A workspace
	// in the form is ignored: the order is for the signed-in business.
	order := url.Values{"plan": {"standard"}, "locations": {"1"}, "contact_name": {"Ann"}, "workspace_id": {"4"}}

	// A member sees no form and can't post one.
	member := planOrderAccount(3, domain.RoleMember, 20)
	if body := sendPlanOrder(h, member, "/billing", nil).Body.String(); strings.Contains(body, section) {
		t.Error("a member sees the order form")
	}
	rec := sendPlanOrder(h, member, "/billing/order", order)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/billing?err=forbidden" || len(repo.orders) != 0 {
		t.Fatalf("member order: %d %q, orders %+v", rec.Code, loc, repo.orders)
	}

	rec = sendPlanOrder(h, owner, "/billing/order", order)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/billing?msg=ordered" {
		t.Fatalf("owner order: %d %q", rec.Code, loc)
	}
	o := repo.orders[3]
	if len(repo.orders) != 1 || o.WorkspaceID != 3 || o.Status != domain.OrderPending || o.Plan != domain.PlanStandard ||
		o.Locations != 1 || o.CreatedBy != owner.User.ID || o.ContactName != "Ann" {
		t.Fatalf("orders = %+v", repo.orders)
	}

	const waiting = "Your order is waiting for payment"
	if body := sendPlanOrder(h, owner, "/billing", nil).Body.String(); !strings.Contains(body, waiting) || strings.Contains(body, section) {
		t.Error("the owner should see the waiting order instead of the form")
	}
	if body := sendPlanOrder(h, other, "/billing", nil).Body.String(); strings.Contains(body, waiting) || !strings.Contains(body, section) {
		t.Error("another business should see its own empty form, not this order")
	}
}

// While early access is on nothing changes: the links are the ones they
// were, no banner shows for a trial, there is no order form, and an order
// is refused.
func TestEarlyAccessKeepsPlanLinksAndRefusesOrders(t *testing.T) {
	setEarlyAccess(t, true)
	r := planOrderRenderer(t)
	for tag, body := range planBanners(t, r) {
		if want := strings.Replace(tag, "%s", "", 1); !strings.Contains(body, want) {
			t.Errorf("early access: dashboard is missing %s", want)
		}
		if strings.Contains(body, "/billing#order") {
			t.Error("early access: dashboard links to the order form")
		}
	}

	owner := planOrderAccount(3, domain.RoleOwner, 2)
	rec := sendPlanOrder(NewDashboardHandler(r), owner, "/dashboard", nil)
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, "/billing#order") || strings.Contains(body, "Intelligent included:") {
		t.Errorf("early access: status %d, or the dashboard shows a plan banner", rec.Code)
	}

	repo := &planOrderRepo{orders: map[int]domain.PlanOrder{}}
	h := NewBillingHandler(r, services.NewBillingService(repo, nil, services.BillingConfig{}))
	if rec := sendPlanOrder(h, owner, "/billing", nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `id="order"`) {
		t.Errorf("early access: status %d, or Billing shows the order form", rec.Code)
	}
	rec = sendPlanOrder(h, owner, "/billing/order", url.Values{"plan": {"standard"}, "contact_name": {"Ann"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/billing" || len(repo.orders) != 0 {
		t.Errorf("early access order: %d %q, orders %+v", rec.Code, loc, repo.orders)
	}
}
