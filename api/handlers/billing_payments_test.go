package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type fakePlanOrders struct {
	repository.SubscriptionRepository
	orders []domain.PlanOrder
	err    error // from CancelOrder and ActivateOrder
}

func (f *fakePlanOrders) Orders(context.Context, bool, int) ([]domain.PlanOrder, error) {
	return f.orders, nil
}

func (f *fakePlanOrders) CancelOrder(context.Context, int, int) error { return f.err }

func (f *fakePlanOrders) ActivateOrder(context.Context, int, int, domain.BillingInterval, string, time.Time) (domain.PlanOrder, time.Time, error) {
	return domain.PlanOrder{}, time.Time{}, f.err
}

type fakePlanLedger struct {
	repository.PlanPaymentRepository
	pays    map[int][]domain.PlanPayment
	listErr error
	recErr  error
	got     []domain.PlanPaymentInput
}

func (f *fakePlanLedger) ForOrders(context.Context, []int) (map[int][]domain.PlanPayment, error) {
	return f.pays, f.listErr
}

func (f *fakePlanLedger) Record(_ context.Context, in domain.PlanPaymentInput, _ time.Time) (domain.PlanPaymentResult, error) {
	f.got = append(f.got, in)
	return domain.PlanPaymentResult{}, f.recErr
}

// staffBilling sends one request to /admin/billing as AumKeeper staff.
func staffBilling(t *testing.T, orders *fakePlanOrders, ledger *fakePlanLedger, method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	svc := services.NewBillingService(orders, nil, services.BillingConfig{AdminEmails: []string{"staff@aumkeeper.test"}}).
		WithPlanPayments(ledger)
	req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(WithAccount(req.Context(), domain.Account{User: domain.User{ID: 1, Email: "staff@aumkeeper.test"}}))
	rec := httptest.NewRecorder()
	NewAdminBillingHandler(featureRenderer(t), svc).ServeHTTP(rec, req)
	return rec
}

func planOrdersByStatus() []domain.PlanOrder {
	at := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	o := domain.PlanOrder{WorkspaceName: "Corner Shop", Plan: domain.PlanStandard, Locations: 1, CreatedAt: at,
		Rate: domain.BillingRate{UnitCents: 6900, Interval: domain.BillingMonth}, PeriodsDue: 1}
	pending, active, launch, cancelled := o, o, o, o
	pending.ID, pending.Status = 1, "pending"
	active.ID, active.Status, active.PeriodsPaid, active.ActivatedAt = 2, "activated", 1, &at
	launch.ID, launch.Status, launch.LaunchOffer, launch.StartFeeCents = 3, "pending", true, 6900
	cancelled.ID, cancelled.Status = 4, "cancelled"
	return []domain.PlanOrder{pending, active, launch, cancelled}
}

func TestAdminBillingTurnsActionsOffWithoutTheLedger(t *testing.T) {
	orders := &fakePlanOrders{orders: planOrdersByStatus()}
	page := staffBilling(t, orders, &fakePlanLedger{listErr: errors.New("ledger down")}, http.MethodGet, "/admin/billing", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "Corner Shop") || !strings.Contains(body, "Recorded payments can't be loaded") {
		t.Fatalf("ledger down: %d, the page should list the orders and say payments can't be loaded", page.Code)
	}
	if strings.Contains(body, `action="/admin/billing/orders/`) {
		t.Error("ledger down: the page still offers to pay, refund or activate an order")
	}

	// With the ledger back the actions return, and money left on a
	// cancelled order can be refunded.
	body = staffBilling(t, orders, &fakePlanLedger{pays: map[int][]domain.PlanPayment{
		2: {{Kind: domain.PlanPaymentReceived, AmountCents: 6900, Method: "cash"}},
		4: {{Kind: domain.PlanPaymentReceived, AmountCents: 2000, Method: "cash"}},
	}}, http.MethodGet, "/admin/billing", nil).Body.String()
	if got := strings.Count(body, `name="kind" value="payment"`); got != 2 {
		t.Errorf("payment forms: %d, want one for each open order", got)
	}
	if got := strings.Count(body, `name="kind" value="refund"`); got != 2 {
		t.Errorf("refund forms: %d, want the active and the cancelled order", got)
	}
	if !strings.Contains(body, "$20.00 still to refund") || strings.Contains(body, "be loaded right now") {
		t.Error("page should show the cancelled order's money and no ledger warning")
	}
}

func TestRejectMalformedPayment(t *testing.T) {
	form := func(amount string) url.Values {
		return url.Values{"kind": {"payment"}, "amount": {amount}, "periods": {"1"}, "method": {"cash"}, "key": {"k"}}
	}
	for _, amount := range []string{"-0.50", "1.+5", "+1", "-0", "1.-5", "0", "", "1 000", "1e3"} {
		ledger := &fakePlanLedger{}
		loc := staffBilling(t, &fakePlanOrders{}, ledger, http.MethodPost, "/admin/billing/orders/1/payments", form(amount)).Header().Get("Location")
		if loc != "/admin/billing?err=amount" || len(ledger.got) != 0 {
			t.Errorf("%q: to %q, recorded %+v", amount, loc, ledger.got)
		}
	}
	ledger := &fakePlanLedger{}
	staffBilling(t, &fakePlanOrders{}, ledger, http.MethodPost, "/admin/billing/orders/1/payments", form("34.50"))
	if len(ledger.got) != 1 || ledger.got[0].AmountCents != 3450 {
		t.Errorf("34.50: recorded %+v", ledger.got)
	}
}

func TestBillingOrderRefusalsAreExplained(t *testing.T) {
	// A changed form with a used key is an error, not a duplicate success.
	pay := url.Values{"kind": {"payment"}, "amount": {"30"}, "periods": {"1"}, "method": {"cash"}, "key": {"k"}}
	loc := staffBilling(t, &fakePlanOrders{}, &fakePlanLedger{recErr: repository.ErrPlanPaymentKeyChanged},
		http.MethodPost, "/admin/billing/orders/1/payments", pay).Header().Get("Location")
	if loc != "/admin/billing?err=changed" {
		t.Errorf("changed form: %q", loc)
	}
	if body := staffBilling(t, &fakePlanOrders{}, &fakePlanLedger{}, http.MethodGet, loc, nil).Body.String(); !strings.Contains(body, "already submitted with different details") {
		t.Error("changed form: the page should say the entry was not recorded")
	}

	// One-step activation for other periods than were paid for.
	loc = staffBilling(t, &fakePlanOrders{err: repository.ErrPaymentPeriods}, &fakePlanLedger{}, http.MethodPost,
		"/admin/billing/orders/1/activate", url.Values{"periods": {"1"}, "interval": {"month"}}).Header().Get("Location")
	if loc != "/admin/billing?err=periods" {
		t.Errorf("other periods: %q", loc)
	}

	// The owner is told why an order that holds money stays open.
	svc := services.NewBillingService(&fakePlanOrders{err: repository.ErrOrderHasPayments}, nil, services.BillingConfig{})
	req := httptest.NewRequest(http.MethodPost, "/billing/order/cancel", strings.NewReader("id=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(WithAccount(req.Context(), domain.Account{User: domain.User{ID: 2}, Workspace: &domain.Workspace{ID: 3}, Role: domain.RoleOwner}))
	rec := httptest.NewRecorder()
	NewBillingHandler(nil, svc).ServeHTTP(rec, req)
	if got := rec.Header().Get("Location"); got != "/billing?err=orderpaid" || billingErrors["orderpaid"] == "" {
		t.Errorf("cancel a paid order: %q", got)
	}
}

// The refund form says what a full refund would really do to the plan.
func TestRefundHintMatchesTheOrder(t *testing.T) {
	const restores = "puts back the plan"
	for outcome, want := range map[string]string{
		domain.FullRefundRestores:  "Refunding all $69.00 " + restores,
		domain.FullRefundEnds:      "Refunding all $69.00 ends the plan",
		domain.FullRefundUntracked: "activated before AumKeeper kept what an order replaces",
		domain.FullRefundChanged:   "the plan has changed since this order",
		domain.FullRefundCard:      "this order replaced a card plan. Check it in Stripe first.",
	} {
		order := planOrdersByStatus()[1]
		order.FullRefund = outcome
		body := staffBilling(t, &fakePlanOrders{orders: []domain.PlanOrder{order}}, &fakePlanLedger{pays: map[int][]domain.PlanPayment{
			2: {{Kind: domain.PlanPaymentReceived, AmountCents: 6900, Method: "cash"}},
		}}, http.MethodGet, "/admin/billing", nil).Body.String()
		// The page escapes apostrophes, so want has none.
		if !strings.Contains(body, want) {
			t.Errorf("%s: the page lacks %q", outcome, want)
		}
		if outcome != domain.FullRefundRestores && strings.Contains(body, restores) {
			t.Errorf("%s: the page promises a restore", outcome)
		}
	}
}
