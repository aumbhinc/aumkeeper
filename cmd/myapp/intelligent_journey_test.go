package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// paidThroughForMonth is the last paid day of one calendar month bought on
// start, the way paidThroughFrom in internal/repository/subscription_repo.go
// computes it: the same day next month, minus one day; when next month lacks
// that day, the end of the shorter month.
func paidThroughForMonth(start time.Time) time.Time {
	y, m, d := start.Date()
	lastDay := time.Date(y, m+2, 0, 0, 0, 0, 0, time.UTC).Day()
	finish := time.Date(y, m+1, min(d, lastDay), 0, 0, 0, 0, time.UTC)
	if finish.Day() < d {
		return finish
	}
	return finish.AddDate(0, 0, -1)
}

// The complete Intelligent subscription journey (Founder Executive Order 021,
// condition 6), through the real handlers with early access off: a business
// is shown the prices, orders Intelligent to pay in person, gets the invoice,
// sales is told, nothing is active until staff record the payment, then the
// owner gets the receipt and the plan is active, with no card and no Stripe.
func TestIntelligentSubscriptionJourney(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	if domain.EarlyAccess {
		t.Fatal("the journey runs with early access off")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_intelligent_journey")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	const salesAddr = "sales@aumkeeper.test"
	inbox := &captureMailer{}
	// No Stripe client, as in production while Stripe is disabled: card
	// checkout cannot start and nothing can be charged automatically.
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{
		BaseURL: "https://app.test", SalesEmail: salesAddr, AdminEmails: []string{"staff@aumkeeper.test"},
	}).WithMailer(inbox)
	ents := services.NewEntitlementService(repository.NewEntitlementRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "journey-owner@example.test")
	owner.Role = domain.RoleOwner
	staff := newAccount(t, ctx, pool, "staff@aumkeeper.test")
	staff.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	// Past the complimentary month and the trial: only a paid plan can
	// give Intelligent from here.
	pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 day'`)
	pool.Exec(ctx, `UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 day'`)

	mux := http.NewServeMux()
	mux.Handle("/billing", handlers.NewBillingHandler(r, svc).WithEntitlements(ents))
	mux.Handle("/billing/", handlers.NewBillingHandler(r, svc).WithEntitlements(ents))
	mux.Handle("/admin/billing", handlers.NewAdminBillingHandler(r, svc))
	mux.Handle("/admin/billing/", handlers.NewAdminBillingHandler(r, svc))

	withSub := func(a domain.Account) domain.Account {
		sub, err := svc.Subscription(ctx, a.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		w := *a.Workspace
		w.Subscription = sub
		a.Workspace = &w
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
	entitlement := func() domain.Entitlement {
		t.Helper()
		e, err := ents.For(ctx, *withSub(owner).Workspace)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	mailTo := func(addr string) []mail.Message {
		var got []mail.Message
		for _, m := range inbox.sent {
			if m.To == addr {
				got = append(got, m)
			}
		}
		return got
	}
	needAll := func(what, text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: missing %q in:\n%s", what, w, text)
			}
		}
	}
	countOrders := func() int {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM plan_orders WHERE workspace_id = $1", ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. Prices as sold.
	free := domain.FreePlan
	intelligent, ok := domain.PlanByKey(domain.PlanIntelligent)
	if !ok || free.Rate.UnitCents != 0 || intelligent.Name != "Intelligent" ||
		intelligent.Rate != (domain.BillingRate{UnitCents: 6900, Interval: domain.BillingMonth}) {
		t.Fatalf("plan definitions: free %+v, intelligent %+v", free.Rate, intelligent.Rate)
	}
	page := do(owner, http.MethodGet, "/billing", nil).Body.String()
	// The billing page has no Free plan card (only Intelligent and Specialist, templates billing.html);
	// Free shows as the owner's plan below.
	needAll("billing page prices", page, "on Free, forever", "Intelligent", "$69", "/month", "Specialist", "Coming soon", "Place order")
	if strings.Contains(page, "$690") {
		t.Error("Specialist must not show a price while it is coming soon")
	}
	if e := entitlement(); e.Tier != domain.TierFree {
		t.Fatalf("before ordering the business should be on Free: %+v", e)
	}
	specialist := url.Values{"plan": {"specialist"}, "locations": {"1"}, "contact_name": {"Ann Lee"}, "contact_phone": {"555-0100"}}
	if rec := do(owner, http.MethodPost, "/billing/order", specialist); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "Specialist is coming soon") {
		t.Errorf("Specialist order: %d, want refused as coming soon", rec.Code)
	}
	if n := countOrders(); n != 0 || len(inbox.sent) != 0 {
		t.Fatalf("a refused Specialist order created %d orders and %d emails", n, len(inbox.sent))
	}

	// 2. Order Intelligent, to pay in person.
	order := url.Values{"plan": {"standard"}, "locations": {"1"}, "contact_name": {"Ann Lee"}, "contact_phone": {"555-0100"}, "notes": {"Evenings are best"}}
	if loc := do(owner, http.MethodPost, "/billing/order", order).Header().Get("Location"); loc != "/billing?msg=ordered" {
		t.Fatalf("order: %q", loc)
	}
	var orderID int
	if err := pool.QueryRow(ctx, "SELECT id FROM plan_orders WHERE workspace_id = $1 AND status = 'pending'", ws).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	needAll("billing page after ordering", do(owner, http.MethodGet, "/billing?msg=ordered", nil).Body.String(),
		"Order placed.", "Your order is waiting for payment", "Intelligent plan", "$69.00/month", "Ann Lee")

	// 3. The invoice, to the owner.
	ref := services.InvoiceNumber(domain.PlanOrder{ID: orderID})
	invoices := mailTo(owner.User.Email)
	if len(invoices) != 1 {
		t.Fatalf("owner got %d emails after ordering, want 1 (the invoice)", len(invoices))
	}
	needAll("invoice subject", invoices[0].Subject, ref, "Intelligent", "$69.00")
	needAll("invoice", invoices[0].Body, "Invoice:     "+ref, "Plan:        Intelligent", "Amount due:  $69.00",
		"1 month", "No card has been charged", "https://app.test/billing")

	// 4. The sales notification.
	notices := mailTo(salesAddr)
	if len(notices) != 1 {
		t.Fatalf("sales got %d emails, want 1", len(notices))
	}
	needAll("sales notice", notices[0].Subject, "New order", "Intelligent")
	needAll("sales notice", notices[0].Body, "Intelligent", "Collect:    $69.00/month", "Ann Lee", "555-0100",
		owner.User.Email, "Evenings are best", "https://app.test/admin/billing")
	if len(inbox.sent) != 2 {
		t.Fatalf("ordering sent %d emails, want 2", len(inbox.sent))
	}

	// 5. Not paid yet: still Free, nothing active.
	if s, err := svc.Subscription(ctx, ws); err != nil || s.Status == domain.SubActive || s.PaidThrough != nil {
		t.Fatalf("an order alone must not activate the plan: %+v, %v", s, err)
	}
	if e := entitlement(); e.Tier != domain.TierFree || e.Source == domain.SourcePlan {
		t.Fatalf("an unpaid order must not entitle: %+v", e)
	}
	unpaid := do(owner, http.MethodGet, "/billing", nil).Body.String()
	needAll("billing page before payment", unpaid, "on Free, forever", "waiting for payment")
	if strings.Contains(unpaid, "Your subscription is active") || strings.Contains(unpaid, "paid in person through") {
		t.Error("billing page shows a plan as active before payment")
	}

	// 6. Staff record the in-person payment. The business owner cannot.
	activate := "/admin/billing/orders/" + strconv.Itoa(orderID) + "/activate"
	paid := url.Values{"periods": {"1"}, "interval": {"month"}}
	if rec := do(owner, http.MethodGet, "/admin/billing", nil); rec.Code != http.StatusNotFound {
		t.Errorf("owner on the admin orders page: %d", rec.Code)
	}
	if rec := do(owner, http.MethodPost, activate, paid); rec.Code != http.StatusNotFound {
		t.Errorf("owner activating their own order: %d", rec.Code)
	}
	if s, _ := svc.Subscription(ctx, ws); s.Status == domain.SubActive || len(inbox.sent) != 2 {
		t.Fatalf("a refused activation changed something: %+v, %d emails", s, len(inbox.sent))
	}
	needAll("admin orders page", do(staff, http.MethodGet, "/admin/billing", nil).Body.String(),
		owner.Workspace.Name, owner.User.Email, "Ann Lee", "Intelligent", "$69.00/month")
	dayOf := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	before := dayOf(time.Now().UTC())
	loc := do(staff, http.MethodPost, activate, paid).Header().Get("Location")
	after := dayOf(time.Now().UTC())
	if !strings.HasPrefix(loc, "/admin/billing?activated=") {
		t.Fatalf("activate: %q", loc)
	}
	// The code reads the clock once, so the paid day is for the date
	// before or after the call (they differ only across midnight UTC).
	wants := []time.Time{paidThroughForMonth(before)}
	if !after.Equal(before) {
		wants = append(wants, paidThroughForMonth(after))
	}
	sub, err := svc.Subscription(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if sub.Status != domain.SubActive || sub.Plan != domain.PlanStandard || sub.Locations != 1 || sub.PaymentMethod != domain.PayInPerson ||
		sub.Rate != (domain.BillingRate{UnitCents: 6900, Interval: domain.BillingMonth}) || sub.PaidThrough == nil ||
		!slices.ContainsFunc(wants, sub.PaidThrough.Equal) {
		t.Fatalf("after activation: %+v, want paid through one of %v", sub, wants)
	}
	through := *sub.PaidThrough
	if want := "/admin/billing?activated=" + through.Format("Jan+2,+2006"); loc != want {
		t.Errorf("activation redirect %q, want %q", loc, want)
	}
	if loc := do(staff, http.MethodPost, activate, paid).Header().Get("Location"); loc != "/admin/billing?err=noorder" {
		t.Errorf("activating the same order twice: %q", loc)
	}

	// 7. The receipt, to the owner only.
	receipts := mailTo(owner.User.Email)
	if len(receipts) != 2 || len(mailTo(salesAddr)) != 1 || len(inbox.sent) != 3 {
		t.Fatalf("emails after payment: owner %d, sales %d, all %d; want 2, 1, 3", len(receipts), len(mailTo(salesAddr)), len(inbox.sent))
	}
	needAll("receipt subject", receipts[1].Subject, "Receipt for "+ref, "$69.00", "Intelligent")
	needAll("receipt", receipts[1].Body, "Payment received", "Invoice:       "+ref, "Plan:          Intelligent",
		"Amount paid:   $69.00", "Active until:  "+through.Format("2 Jan 2006")+" (inclusive)", "https://app.test/billing")

	// 8. The plan is active, paid by payment.
	active := do(owner, http.MethodGet, "/billing", nil).Body.String()
	needAll("billing page after payment", active, "Active", "Your subscription is active", "Intelligent plan", "$69.00/month",
		"paid in person through "+through.Format("Jan 2, 2006"), "Your plan")
	if strings.Contains(active, "waiting for payment") {
		t.Error("the paid order still shows as waiting")
	}
	if e := entitlement(); e.Tier != domain.TierIntelligent || e.Source != domain.SourcePlan {
		t.Fatalf("after payment the entitlement is %+v, want Intelligent by plan", e)
	}
	var status string
	pool.QueryRow(ctx, "SELECT status FROM plan_orders WHERE id = $1", orderID).Scan(&status)
	if status != domain.OrderActivated {
		t.Errorf("order status %q", status)
	}

	// 9. No card, no automatic charge: card checkout is neither offered nor
	// startable, and the billing service has no Stripe client to call.
	for what, text := range map[string]string{"before payment": unpaid, "after payment": active} {
		if strings.Contains(text, "Review card checkout") || strings.Contains(text, "Continue to payment") {
			t.Errorf("billing page offers card checkout %s", what)
		}
	}
	if svc.Enabled() || svc.CardEnabled(domain.PlanStandard) {
		t.Error("card payment is enabled")
	}
	checkout := do(owner, http.MethodPost, "/billing/checkout", url.Values{"plan": {"standard"}, "locations": {"1"}})
	if got := checkout.Header().Get("Location"); got != "/billing?err=disabled" {
		t.Errorf("card checkout answered %q, want it refused as not set up", got)
	}
	if s, _ := svc.Subscription(ctx, ws); s.StripeCustomerID != "" || s.StripeSubscriptionID != "" {
		t.Errorf("the business has Stripe ids: %+v", s)
	}

	// 10. Audit: the order and its activation are in the owner's history.
	events, err := repository.NewAuditStore(repos).List(ctx, ws, owner.User.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	requireEvent := func(subject, action, actor, field string) {
		t.Helper()
		for _, e := range events {
			if e.Subject == subject && e.Action == action && e.Actor == actor && slices.Contains(e.Fields, field) {
				return
			}
		}
		t.Errorf("audit history lacks %s %s by %s changing %s: %+v", subject, action, actor, field, events)
	}
	requireEvent("billing order", "insert", owner.User.Email, "plan")
	requireEvent("billing order", "update", staff.User.Email, "status")
	requireEvent("billing order", "update", staff.User.Email, "months paid")
	requireEvent("billing subscription", "update", staff.User.Email, "paid through")
	requireEvent("billing subscription", "update", staff.User.Email, "status")
	for _, e := range events {
		if strings.Contains(fmt.Sprint(e), "555-0100") || strings.Contains(fmt.Sprint(e), "Evenings") {
			t.Errorf("audit history exposes the order's contact details: %+v", e)
		}
	}
}
