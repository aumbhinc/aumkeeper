package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// An in-person plan covers whole calendar months: a month paid on 1 March
// runs through 31 March, and each renewal picks up the day after the last
// paid day. A start on a day the next month lacks (31 January) runs to the
// end of the shorter month, and the renewal then starts on the 1st (#542).
func TestPaidThroughCoversWholeMonths(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE trial_emails, plan_orders, subscriptions, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repo := NewSubscriptionRepository(New(pool))
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	pay := func(wsID int, key string, periods int, on, want time.Time) {
		t.Helper()
		plan, _ := domain.PlanByKey(key)
		o, err := repo.CreateOrder(ctx, domain.PlanOrder{WorkspaceID: wsID, Plan: plan.Key, Locations: 1,
			Rate: plan.Rate, ContactName: "Ann"})
		if err != nil {
			t.Fatal(err)
		}
		_, through, err := repo.ActivateOrder(ctx, o.ID, periods, plan.Rate.Interval, "admin@example.com", on)
		if err != nil {
			t.Fatal(err)
		}
		if !through.Equal(want) {
			t.Errorf("%d %s paid on %s: through %s, want %s", periods, plan.Rate.Interval,
				on.Format(time.DateOnly), through.Format(time.DateOnly), want.Format(time.DateOnly))
		}
		sub, err := repo.Get(ctx, wsID)
		if err != nil {
			t.Fatal(err)
		}
		if sub.PaidThrough == nil || !sub.PaidThrough.Equal(want) {
			t.Errorf("stored paid-through %v, want %s", sub.PaidThrough, want.Format(time.DateOnly))
		}
	}
	shop := func(email string) int { return newWorkspace(t, ctx, pool, email).ID }

	// Paid on the 1st: the whole month, in 31-day and 30-day months.
	march := shop("march@example.com")
	pay(march, domain.PlanStandard, 1, day(2027, 3, 1), day(2027, 3, 31))
	pay(march, domain.PlanStandard, 1, day(2027, 3, 20), day(2027, 4, 30))
	pay(march, domain.PlanStandard, 1, day(2027, 4, 2), day(2027, 5, 31))
	may := shop("may@example.com")
	pay(may, domain.PlanStandard, 1, day(2027, 5, 1), day(2027, 5, 31))

	// Paid mid-month: through the day before the same day next time.
	mid := shop("mid@example.com")
	pay(mid, domain.PlanStandard, 3, day(2027, 3, 15), day(2027, 6, 14))
	pay(mid, domain.PlanStandard, 1, day(2027, 6, 1), day(2027, 7, 14))

	// Paid on 31 January: through the end of February, then whole months
	// from 1 March, not stuck on the 28th.
	jan := shop("jan@example.com")
	pay(jan, domain.PlanStandard, 1, day(2027, 1, 31), day(2027, 2, 28))
	pay(jan, domain.PlanStandard, 1, day(2027, 2, 20), day(2027, 3, 31))
	pay(jan, domain.PlanStandard, 2, day(2027, 3, 15), day(2027, 5, 31))
	leap := shop("leap@example.com")
	pay(leap, domain.PlanStandard, 1, day(2028, 1, 31), day(2028, 2, 29))
	end := shop("monthend@example.com")
	pay(end, domain.PlanStandard, 1, day(2027, 3, 31), day(2027, 4, 30))
	pay(end, domain.PlanStandard, 1, day(2027, 4, 30), day(2027, 5, 31))

	// Renewing after the plan lapsed counts from the day of payment.
	lapsed := shop("lapsed@example.com")
	pay(lapsed, domain.PlanStandard, 1, day(2027, 3, 1), day(2027, 3, 31))
	pay(lapsed, domain.PlanStandard, 1, day(2027, 4, 10), day(2027, 5, 9))

	// Weekly plans run seven days a week paid, Monday through Sunday.
	weekly := shop("weekly@example.com")
	pay(weekly, domain.PlanSpecialist, 2, day(2027, 3, 1), day(2027, 3, 14))
	pay(weekly, domain.PlanSpecialist, 1, day(2027, 3, 10), day(2027, 3, 21))
}

// A business on an in-person plan can't be deleted while the plan runs or
// during its grace period, but once the plan has ended the owner can delete
// the business, even though nobody changed its stored status (#542).
func TestLapsedInPersonPlanAllowsDeletion(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE trial_emails, plan_orders, subscriptions, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repos := New(pool)
	ws := newWorkspace(t, ctx, pool, "lapsing@example.com").ID
	if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'standard', locations = 1,
		payment_method = 'in_person', billing_interval = 'month', unit_price_cents = 6900
		WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		paidThrough string
		deletes     bool
	}{
		{"CURRENT_DATE + 5", false}, // paid up
		{"CURRENT_DATE - 3", false}, // past due, in the grace period
		{"CURRENT_DATE - 20", true}, // ended
	} {
		if _, err := pool.Exec(ctx, "UPDATE subscriptions SET paid_through = "+c.paidThrough+" WHERE workspace_id = $1", ws); err != nil {
			t.Fatal(err)
		}
		err := DeleteWorkspace(ctx, repos, ws, "lapsing@example.com")
		if c.deletes && err != nil {
			t.Fatalf("paid through %s: %v, want the business deleted", c.paidThrough, err)
		}
		if !c.deletes && !errors.Is(err, ErrPlanActive) {
			t.Fatalf("paid through %s: %v, want ErrPlanActive", c.paidThrough, err)
		}
	}
	var left int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM workspaces WHERE id = $1", ws).Scan(&left); err != nil || left != 0 {
		t.Fatalf("business still there: %d, %v", left, err)
	}
}
