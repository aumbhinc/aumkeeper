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

// Regressions from the review of #1014 (#938): money recorded on an order
// can always be refunded, every activation covers the periods that were
// paid for, and a reused form key is a duplicate only when nothing changed.
func TestPlanPaymentReviewFindings(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "TRUNCATE plan_payments, trial_emails, plan_orders, subscriptions, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	subs := NewSubscriptionRepository(New(pool))
	pays := NewPlanPaymentRepository(New(pool))
	standard, _ := domain.PlanByKey(domain.PlanStandard)
	rate := standard.Rate.UnitCents
	today := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

	order := func(t *testing.T, email string) domain.PlanOrder {
		t.Helper()
		o, err := subs.CreateOrder(ctx, domain.PlanOrder{WorkspaceID: newWorkspace(t, ctx, pool, email).ID,
			Plan: standard.Key, Locations: 1, Rate: standard.Rate, ContactName: "Ann"})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	entry := func(o domain.PlanOrder, kind domain.PlanPaymentKind, cents, periods int, key string) domain.PlanPaymentInput {
		return domain.PlanPaymentInput{OrderID: o.ID, Kind: kind, AmountCents: cents, Periods: periods,
			Method: "cash", Reference: "till 1", Key: key, RecordedBy: "staff@aumkeeper.test"}
	}
	ledger := func(t *testing.T, o domain.PlanOrder) (rows, net int, status string) {
		t.Helper()
		got, err := pays.ForOrders(ctx, []int{o.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range got[o.ID] {
			if p.Kind == domain.PlanPaymentRefund {
				net -= p.AmountCents
			} else {
				net += p.AmountCents
			}
		}
		if err := pool.QueryRow(ctx, `SELECT status FROM plan_orders WHERE id = $1`, o.ID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return len(got[o.ID]), net, status
	}

	t.Run("an order holding money is refunded before it is cancelled", func(t *testing.T) {
		o := order(t, "cancel@example.com")
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentReceived, 2000, 1, "cancel-pay"), today); err != nil {
			t.Fatal(err)
		}
		if err := subs.CancelOrder(ctx, o.WorkspaceID, o.ID); !errors.Is(err, ErrOrderHasPayments) {
			t.Fatalf("cancel with $20 recorded: err %v, want ErrOrderHasPayments", err)
		}
		if _, _, status := ledger(t, o); status != "pending" {
			t.Fatalf("a refused cancellation left the order %s", status)
		}
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentRefund, 2000, 0, "cancel-refund"), today); err != nil {
			t.Fatalf("refund: %v", err)
		}
		if err := subs.CancelOrder(ctx, o.WorkspaceID, o.ID); err != nil {
			t.Fatalf("cancel after the refund: %v", err)
		}
		if _, net, status := ledger(t, o); net != 0 || status != "cancelled" {
			t.Errorf("after cancelling: %d cents, %s", net, status)
		}
	})

	t.Run("money on a cancelled order can still be refunded", func(t *testing.T) {
		o := order(t, "stranded@example.com")
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentReceived, 2000, 1, "stranded-pay"), today); err != nil {
			t.Fatal(err)
		}
		// As a machine still running the release before this one would.
		if _, err := pool.Exec(ctx, `UPDATE plan_orders SET status = 'cancelled' WHERE id = $1`, o.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentReceived, 100, 0, "stranded-more"), today); !errors.Is(err, ErrOrderClosed) {
			t.Errorf("payment on a cancelled order: err %v, want ErrOrderClosed", err)
		}
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentRefund, 2001, 0, "stranded-over"), today); !errors.Is(err, ErrRefundOverPaid) {
			t.Errorf("refund over paid: err %v, want ErrRefundOverPaid", err)
		}
		res, err := pays.Record(ctx, entry(o, domain.PlanPaymentRefund, 2000, 0, "stranded-refund"), today)
		if err != nil || res.PaidCents != 0 || res.Reversed || res.Order.Status != "cancelled" {
			t.Fatalf("refund on a cancelled order: %+v, %v", res, err)
		}
	})

	t.Run("a payment and a cancellation at once never strand money", func(t *testing.T) {
		for i := range 10 {
			o := order(t, fmt.Sprintf("race%d@example.com", i))
			paid := make(chan error, 1)
			go func() {
				_, err := pays.Record(ctx, entry(o, domain.PlanPaymentReceived, 2000, 1, fmt.Sprintf("race-%d", i)), today)
				paid <- err
			}()
			cancelErr := subs.CancelOrder(ctx, o.WorkspaceID, o.ID)
			payErr := <-paid
			_, net, status := ledger(t, o)
			switch {
			case cancelErr == nil && errors.Is(payErr, ErrOrderClosed) && net == 0 && status == "cancelled":
			case errors.Is(cancelErr, ErrOrderHasPayments) && payErr == nil && net == 2000 && status == "pending":
			default:
				t.Fatalf("cancel %v, payment %v: %d cents on a %s order", cancelErr, payErr, net, status)
			}
		}
	})

	t.Run("one-step activation covers the periods paid for", func(t *testing.T) {
		o := order(t, "periods@example.com")
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentReceived, rate+1100, 2, "periods-pay"), today); err != nil {
			t.Fatal(err)
		}
		for _, periods := range []int{1, 3} {
			if _, _, err := subs.ActivateOrder(ctx, o.ID, periods, domain.BillingMonth, "staff@aumkeeper.test", today); !errors.Is(err, ErrPaymentPeriods) {
				t.Errorf("activating %d of 2 periods: err %v, want ErrPaymentPeriods", periods, err)
			}
		}
		if rows, net, status := ledger(t, o); rows != 1 || net != rate+1100 || status != "pending" {
			t.Fatalf("a refused activation changed the order: %d rows, %d cents, %s", rows, net, status)
		}
		got, through, err := subs.ActivateOrder(ctx, o.ID, 2, domain.BillingMonth, "staff@aumkeeper.test", today)
		if err != nil || got.PeriodsPaid != 2 || !through.Equal(time.Date(2027, 2, 16, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("activating both periods: %+v through %v, %v", got, through, err)
		}
		if rows, net, status := ledger(t, o); rows != 2 || net != 2*rate || status != "activated" {
			t.Errorf("after activation: %d rows, %d cents, %s", rows, net, status)
		}
	})

	t.Run("a reused key is a duplicate only when nothing changed", func(t *testing.T) {
		o := order(t, "replay@example.com")
		in := entry(o, domain.PlanPaymentReceived, 2000, 2, "replay")
		first, err := pays.Record(ctx, in, today)
		if err != nil {
			t.Fatal(err)
		}
		for name, change := range map[string]func(*domain.PlanPaymentInput){
			"amount":    func(in *domain.PlanPaymentInput) { in.AmountCents = 3000 },
			"kind":      func(in *domain.PlanPaymentInput) { in.Kind = domain.PlanPaymentRefund },
			"method":    func(in *domain.PlanPaymentInput) { in.Method = "check" },
			"reference": func(in *domain.PlanPaymentInput) { in.Reference = "till 2" },
			"periods":   func(in *domain.PlanPaymentInput) { in.Periods = 3 },
		} {
			changed := in
			change(&changed)
			if res, err := pays.Record(ctx, changed, today); !errors.Is(err, ErrPlanPaymentKeyChanged) || res.Duplicate {
				t.Errorf("changed %s: duplicate %t, err %v, want ErrPlanPaymentKeyChanged", name, res.Duplicate, err)
			}
		}
		again, err := pays.Record(ctx, in, today)
		if err != nil || !again.Duplicate || again.Payment.ID != first.Payment.ID {
			t.Errorf("identical retry: %+v, %v", again, err)
		}
		// Still a plain retry after the order has moved on.
		if _, err := pays.Record(ctx, entry(o, domain.PlanPaymentReceived, 2*rate-2000, 0, "replay-rest"), today); err != nil {
			t.Fatal(err)
		}
		if again, err = pays.Record(ctx, in, today); err != nil || !again.Duplicate || again.Payment.ID != first.Payment.ID {
			t.Errorf("identical retry after activation: %+v, %v", again, err)
		}
		if rows, net, _ := ledger(t, o); rows != 2 || net != 2*rate {
			t.Errorf("ledger after the retries: %d rows, %d cents", rows, net)
		}
	})
}

// A full refund puts back the whole subscription the order replaced, not
// only its paid-through day, and never undoes a later change (#1014 review).
func TestFullRefundRestoresTheSubscription(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "TRUNCATE plan_payments, trial_emails, plan_orders, subscriptions, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	subs := NewSubscriptionRepository(New(pool))
	pays := NewPlanPaymentRepository(New(pool))
	standard, _ := domain.PlanByKey(domain.PlanStandard)
	specialist, _ := domain.PlanByKey(domain.PlanSpecialist)
	today := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

	keys := 0
	record := func(o domain.PlanOrder, kind domain.PlanPaymentKind, cents int, on time.Time) (domain.PlanPaymentResult, error) {
		keys++
		in := domain.PlanPaymentInput{OrderID: o.ID, Kind: kind, AmountCents: cents, Method: "cash",
			Key: fmt.Sprintf("restore-%d", keys), RecordedBy: "staff@aumkeeper.test"}
		if kind == domain.PlanPaymentReceived {
			in.Periods = 1
		}
		return pays.Record(ctx, in, on)
	}
	// buy orders one period of a plan and pays for it in full.
	buy := func(t *testing.T, wsID int, plan domain.PlanOption, locations int) (domain.PlanOrder, int) {
		t.Helper()
		o, err := subs.CreateOrder(ctx, domain.PlanOrder{WorkspaceID: wsID, Plan: plan.Key, Locations: locations,
			Rate: plan.Rate, ContactName: "Ann"})
		if err != nil {
			t.Fatal(err)
		}
		cents := plan.Rate.TotalCents(locations)
		if res, err := record(o, domain.PlanPaymentReceived, cents, today); err != nil || !res.Activated {
			t.Fatalf("pay %d: %+v, %v", cents, res, err)
		}
		return o, cents
	}
	refund := func(t *testing.T, o domain.PlanOrder, cents int, on time.Time) domain.PlanPaymentResult {
		t.Helper()
		res, err := record(o, domain.PlanPaymentRefund, cents, on)
		if err != nil || !res.Reversed || res.Order.Status != "refunded" || res.PaidCents != 0 {
			t.Fatalf("refund of %d: %+v, %v", cents, res, err)
		}
		return res
	}
	// stored is the subscription as saved, whatever today's date is.
	stored := func(t *testing.T, wsID int) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `
			SELECT ROW(status, plan, locations, billing_interval, unit_price_cents, payment_method, paid_through, trial_ends_at)::text
			FROM subscriptions WHERE workspace_id = $1`, wsID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	for _, c := range []struct {
		name          string
		first, second domain.PlanOption
		from, to      int // locations
	}{
		{"upgrade from Standard to Specialist", standard, specialist, 1, 2},
		{"added locations", specialist, specialist, 1, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := newWorkspace(t, ctx, pool, fmt.Sprintf("restore-%d-%d@example.com", c.from, c.to)).ID
			buy(t, ws, c.first, c.from)
			before := stored(t, ws)
			o, cents := buy(t, ws, c.second, c.to)
			if stored(t, ws) == before {
				t.Fatal("the second order changed nothing")
			}
			if res := refund(t, o, cents, today); res.Ended || res.PaidThrough == nil {
				t.Errorf("result: %+v, want earlier paid days left", res)
			}
			if got := stored(t, ws); got != before {
				t.Errorf("after the refund: %s\nbefore the order: %s", got, before)
			}
		})
	}

	t.Run("paid during the free trial", func(t *testing.T) {
		ws := newWorkspace(t, ctx, pool, "restore-trial@example.com").ID
		before := stored(t, ws)
		o, cents := buy(t, ws, standard, 1)
		if res := refund(t, o, cents, today); res.Ended || res.PaidThrough != nil {
			t.Errorf("result: %+v, want the trial back", res)
		}
		if got := stored(t, ws); got != before {
			t.Errorf("after the refund: %s\nbefore the order: %s", got, before)
		}
	})

	t.Run("an expired order never moves the paid-through day later", func(t *testing.T) {
		later := time.Date(2027, 3, 10, 0, 0, 0, 0, time.UTC)
		ws := newWorkspace(t, ctx, pool, "restore-expired@example.com").ID
		buy(t, ws, standard, 1)
		before := stored(t, ws) // paid through 16 Jan 2027
		o, cents := buy(t, ws, standard, 1)
		if res := refund(t, o, cents, later); !res.Ended {
			t.Errorf("result: %+v, want no paid days left", res)
		}
		if got := stored(t, ws); got != before {
			t.Errorf("after the refund: %s\nbefore the order: %s", got, before)
		}

		// With no subscription before the order, its own last day stands.
		ws = newWorkspace(t, ctx, pool, "restore-none@example.com").ID
		if _, err := pool.Exec(ctx, `DELETE FROM subscriptions WHERE workspace_id = $1`, ws); err != nil {
			t.Fatal(err)
		}
		o, cents = buy(t, ws, standard, 1)
		if res := refund(t, o, cents, later); !res.Ended {
			t.Errorf("result: %+v, want the plan ended", res)
		}
		if got, want := stored(t, ws), "(canceled,standard,1,month,6900,in_person,2027-01-16,)"; got != want {
			t.Errorf("after the refund: %s, want %s", got, want)
		}
	})

	t.Run("a later change is not overwritten", func(t *testing.T) {
		ws := newWorkspace(t, ctx, pool, "restore-changed@example.com").ID
		o, cents := buy(t, ws, specialist, 1)
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET locations = 5 WHERE workspace_id = $1`, ws); err != nil {
			t.Fatal(err)
		}
		before := stored(t, ws)
		if _, err := record(o, domain.PlanPaymentRefund, cents, today); !errors.Is(err, ErrRefundSuperseded) {
			t.Errorf("refund: err %v, want ErrRefundSuperseded", err)
		}
		if got := stored(t, ws); got != before {
			t.Errorf("a refused refund changed the plan: %s, was %s", got, before)
		}
	})

	t.Run("a card plan is not put back", func(t *testing.T) {
		for _, status := range []string{"active", "past_due", "trialing"} {
			ws := newWorkspace(t, ctx, pool, "restore-card-"+status+"@example.com").ID
			if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = $2, plan = 'standard', unit_price_cents = 6900,
				stripe_subscription_id = 'sub_' || $2 WHERE workspace_id = $1`, ws, status); err != nil {
				t.Fatal(err)
			}
			o, cents := buy(t, ws, standard, 1)
			before := stored(t, ws)
			if _, err := record(o, domain.PlanPaymentRefund, cents, today); !errors.Is(err, ErrRefundCardPlan) {
				t.Errorf("%s card plan: err %v, want ErrRefundCardPlan", status, err)
			}
			if got := stored(t, ws); got != before {
				t.Errorf("%s card plan: a refused refund changed the plan: %s, was %s", status, got, before)
			}
			if got, err := pays.ForOrders(ctx, []int{o.ID}); err != nil || len(got[o.ID]) != 1 {
				t.Errorf("%s card plan: ledger %+v, %v, want only the payment", status, got[o.ID], err)
			}
		}

		// A card plan that had already ended has nothing left to end.
		ws := newWorkspace(t, ctx, pool, "restore-card-canceled@example.com").ID
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'canceled', plan = 'none',
			stripe_subscription_id = 'sub_canceled' WHERE workspace_id = $1`, ws); err != nil {
			t.Fatal(err)
		}
		before := stored(t, ws)
		o, cents := buy(t, ws, standard, 1)
		refund(t, o, cents, today)
		if got := stored(t, ws); got != before {
			t.Errorf("after the refund: %s\nbefore the order: %s", got, before)
		}
	})

	t.Run("an order activated before this was kept is refused", func(t *testing.T) {
		ws := newWorkspace(t, ctx, pool, "restore-legacy@example.com").ID
		o, cents := buy(t, ws, standard, 1)
		// As the release before this one would have left it.
		if _, err := pool.Exec(ctx, `UPDATE plan_orders SET paid_through_before = NULL, paid_through_after = NULL, status_before = NULL,
			plan_before = NULL, locations_before = NULL, billing_interval_before = NULL, unit_price_cents_before = NULL,
			payment_method_before = NULL WHERE id = $1`, o.ID); err != nil {
			t.Fatal(err)
		}
		before := stored(t, ws)
		if _, err := record(o, domain.PlanPaymentRefund, cents, today); !errors.Is(err, ErrRefundUntracked) {
			t.Errorf("refund: err %v, want ErrRefundUntracked", err)
		}
		if got := stored(t, ws); got != before {
			t.Errorf("a refused refund changed the plan: %s, was %s", got, before)
		}
	})
}
