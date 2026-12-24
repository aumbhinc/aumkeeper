package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Manual subscription payments (#938): partial payments add up to the
// amount due and then activate the plan; a resubmitted form records
// nothing; refunds never exceed what was paid; a full refund of the
// latest order puts back the subscription it replaced; every entry is
// audited and the ledger is append-only.
func TestPlanPayments(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE plan_payments, trial_emails, plan_orders, subscriptions, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	subs := NewSubscriptionRepository(New(pool))
	pays := NewPlanPaymentRepository(New(pool))
	standard, _ := domain.PlanByKey(domain.PlanStandard)
	rate := standard.Rate.UnitCents // per month, one location
	today := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

	n := 0
	order := func(wsID int) domain.PlanOrder {
		t.Helper()
		o, err := subs.CreateOrder(ctx, domain.PlanOrder{WorkspaceID: wsID, Plan: standard.Key, Locations: 1,
			Rate: standard.Rate, ContactName: "Ann"})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	record := func(o domain.PlanOrder, kind domain.PlanPaymentKind, cents, periods int) (domain.PlanPaymentResult, error) {
		n++
		return pays.Record(ctx, domain.PlanPaymentInput{OrderID: o.ID, Kind: kind, AmountCents: cents, Periods: periods,
			Method: "cash", Key: fmt.Sprintf("k%d", n), RecordedBy: "staff@aumkeeper.test"}, today)
	}
	mustRecord := func(o domain.PlanOrder, kind domain.PlanPaymentKind, cents, periods int) domain.PlanPaymentResult {
		t.Helper()
		res, err := record(o, kind, cents, periods)
		if err != nil {
			t.Fatalf("%s of %d: %v", kind, cents, err)
		}
		return res
	}
	sub := func(wsID int) domain.Subscription {
		t.Helper()
		s, err := subs.Get(ctx, wsID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Two months, paid in two parts: nothing activates until the balance is paid.
	ws := newWorkspace(t, ctx, pool, "partial@example.com")
	o := order(ws.ID)
	res := mustRecord(o, domain.PlanPaymentReceived, rate, 2)
	if res.Activated || res.DueCents != 2*rate || res.PaidCents != rate || res.BalanceCents() != rate || res.Order.Status != "pending" {
		t.Fatalf("after the first part: %+v", res)
	}
	if _, err := record(o, domain.PlanPaymentReceived, 100, 3); !errors.Is(err, ErrPaymentPeriods) {
		t.Errorf("different periods: err %v, want ErrPaymentPeriods", err)
	}
	if _, err := record(o, domain.PlanPaymentReceived, rate+1, 0); !errors.Is(err, ErrPaymentOverBalance) {
		t.Errorf("overpayment: err %v, want ErrPaymentOverBalance", err)
	}

	// The same form submitted twice records once.
	in := domain.PlanPaymentInput{OrderID: o.ID, Kind: domain.PlanPaymentReceived, AmountCents: rate,
		Method: "check", Reference: "#1042", Key: "same-form", RecordedBy: "staff@aumkeeper.test"}
	res, err = pays.Record(ctx, in, today)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Activated || res.Order.Status != "activated" || res.PaidCents != 2*rate || res.PaidThrough == nil ||
		!res.PaidThrough.Equal(day(2027, 2, 16)) {
		t.Fatalf("paying the balance: %+v (through %v)", res, res.PaidThrough)
	}
	again, err := pays.Record(ctx, in, today)
	if err != nil || !again.Duplicate || again.Payment.ID != res.Payment.ID || again.PaidCents != 2*rate {
		t.Fatalf("resubmitted form: %+v, %v", again, err)
	}
	if s := sub(ws.ID); s.Status != "active" || s.PaidThrough == nil || !s.PaidThrough.Equal(day(2027, 2, 16)) {
		t.Fatalf("subscription after paying: %+v", s)
	}
	if _, err := record(o, domain.PlanPaymentReceived, 1, 0); !errors.Is(err, ErrOrderClosed) {
		t.Errorf("payment on an activated order: err %v, want ErrOrderClosed", err)
	}
	other := order(newWorkspace(t, ctx, pool, "other@example.com").ID)
	if _, err := pays.Record(ctx, domain.PlanPaymentInput{OrderID: other.ID, Kind: domain.PlanPaymentReceived,
		AmountCents: rate, Periods: 1, Method: "cash", Key: "same-form"}, today); !errors.Is(err, ErrPaymentKeyReused) {
		t.Errorf("key reused for another order: err %v", err)
	}

	// A partial refund keeps the dates; refunds never exceed what was paid.
	res = mustRecord(o, domain.PlanPaymentRefund, 500, 0)
	if res.Reversed || res.PaidCents != 2*rate-500 || res.Order.Status != "activated" {
		t.Fatalf("partial refund: %+v", res)
	}
	if s := sub(ws.ID); !s.PaidThrough.Equal(day(2027, 2, 16)) {
		t.Errorf("partial refund moved paid-through to %v", s.PaidThrough)
	}
	if _, err := record(o, domain.PlanPaymentRefund, 2*rate, 0); !errors.Is(err, ErrRefundOverPaid) {
		t.Errorf("refund over paid: err %v, want ErrRefundOverPaid", err)
	}

	// Refunding the rest of a first plan puts back the free trial.
	res = mustRecord(o, domain.PlanPaymentRefund, 2*rate-500, 0)
	if !res.Reversed || res.Ended || res.PaidThrough != nil || res.PaidCents != 0 || res.Order.Status != "refunded" {
		t.Fatalf("full refund: %+v", res)
	}
	if s := sub(ws.ID); s.Status != "trialing" || s.Plan != "trial" || s.PaidThrough != nil {
		t.Fatalf("subscription after the full refund: %+v", s)
	}
	if _, err := record(o, domain.PlanPaymentRefund, 1, 0); !errors.Is(err, ErrOrderClosed) {
		t.Errorf("refund on a refunded order: err %v", err)
	}

	// A renewal stacks on the first order. The first can't be fully
	// refunded while the renewal holds its days; refunding the renewal
	// restores the first order's paid-through day exactly.
	ws2 := newWorkspace(t, ctx, pool, "renew@example.com")
	first := order(ws2.ID)
	mustRecord(first, domain.PlanPaymentReceived, rate, 1)
	renewal := order(ws2.ID)
	res = mustRecord(renewal, domain.PlanPaymentReceived, 3*rate, 3)
	if !res.Activated || !res.PaidThrough.Equal(day(2027, 4, 16)) {
		t.Fatalf("renewal: %+v (through %v)", res, res.PaidThrough)
	}
	if _, err := record(first, domain.PlanPaymentRefund, rate, 0); !errors.Is(err, ErrRefundSuperseded) {
		t.Errorf("full refund under a later renewal: err %v, want ErrRefundSuperseded", err)
	}
	res = mustRecord(renewal, domain.PlanPaymentRefund, 3*rate, 0)
	if !res.Reversed || res.Ended || res.PaidThrough == nil || !res.PaidThrough.Equal(day(2027, 1, 16)) {
		t.Fatalf("refunding the renewal: %+v (through %v)", res, res.PaidThrough)
	}
	if s := sub(ws2.ID); s.Status != "active" || !s.PaidThrough.Equal(day(2027, 1, 16)) {
		t.Fatalf("subscription after refunding the renewal: %+v", s)
	}

	// One-step activation (the older form) records the amount collected.
	ws3 := newWorkspace(t, ctx, pool, "onestep@example.com")
	legacy := order(ws3.ID)
	if _, _, err := subs.ActivateOrder(ctx, legacy.ID, 2, domain.BillingMonth, "staff@aumkeeper.test", today); err != nil {
		t.Fatal(err)
	}
	got, err := pays.ForOrders(ctx, []int{legacy.ID, o.ID})
	if err != nil {
		t.Fatal(err)
	}
	if l := got[legacy.ID]; len(l) != 1 || l[0].AmountCents != 2*rate || l[0].Kind != domain.PlanPaymentReceived {
		t.Errorf("one-step activation ledger: %+v", l)
	}
	if l := got[o.ID]; len(l) != 4 || l[1].Reference != "#1042" || l[3].Kind != domain.PlanPaymentRefund {
		t.Errorf("order ledger: %+v", l)
	}

	// Every entry is audited on its business; the ledger is append-only.
	var audited int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE workspace_id = $1 AND subject IN ('billing payment', 'billing refund')`,
		ws.ID).Scan(&audited); err != nil || audited != 4 {
		t.Errorf("audit events for %d entries: %d, %v", 4, audited, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE plan_payments SET amount_cents = 1`); err == nil {
		t.Error("a payment was edited")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM plan_payments`); err == nil {
		t.Error("a payment was deleted")
	}
}
