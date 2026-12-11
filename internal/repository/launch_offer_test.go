package repository

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The first year: a business that never paid buys its first year of
// Standard with one start fee: the sign-up price within a week of signing
// up, the regular first-year price after. There is no limit on how many
// businesses can claim it; a business that already paid orders monthly.
func TestLaunchOffer(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE trial_emails, plan_orders, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repo := NewSubscriptionRepository(New(pool))
	standard, _ := domain.PlanByKey(domain.PlanStandard)
	order := func(wsID int) domain.PlanOrder {
		t.Helper()
		o, err := repo.CreateOrder(ctx, domain.PlanOrder{WorkspaceID: wsID, Plan: standard.Key, Locations: 1,
			Rate: standard.Rate, ContactName: "Ann", LaunchOffer: true})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	offer := func(wsID int) domain.LaunchOffer {
		t.Helper()
		o, err := repo.LaunchOffer(ctx, wsID)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}

	// Just signed up: the sign-up price, ending a week after sign-up.
	first := newWorkspace(t, ctx, pool, "first@example.com")
	if got := offer(first.ID); !got.Eligible || got.FeeCents != domain.SignupFeeCents ||
		got.SignupPriceEnds.Before(time.Now().Add(domain.SignupPriceWindow-time.Hour)) {
		t.Fatalf("new trial: %+v", got)
	}
	o := order(first.ID)
	if !o.LaunchOffer || o.StartFeeCents != domain.SignupFeeCents {
		t.Fatalf("first order %+v, want the first year at the sign-up price", o)
	}
	if got := offer(first.ID); got.Eligible {
		t.Errorf("after claiming: %+v", got)
	}

	// Activation covers 12 months, whatever the admin typed, and renews
	// at the normal monthly Standard price.
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	act, through, err := repo.ActivateOrder(ctx, o.ID, 1, domain.BillingMonth, "admin@example.com", today)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2027, 12, 9, 0, 0, 0, 0, time.UTC); !through.Equal(want) || act.PeriodsPaid != domain.LaunchOfferMonths {
		t.Errorf("paid through %v for %d months, want %v for %d", through, act.PeriodsPaid, want, domain.LaunchOfferMonths)
	}
	sub, err := repo.Get(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sub.Status != domain.SubActive || sub.Rate.UnitCents != 6900 || sub.Rate.Interval != domain.BillingMonth {
		t.Errorf("subscription %+v, want active at $69/month", sub)
	}

	// A renewal order from the same business is a normal monthly order.
	if o := order(first.ID); o.LaunchOffer || o.StartFeeCents != 0 {
		t.Errorf("renewal %+v must not be a first-year order", o)
	}

	// A cancelled first-year order can be placed again.
	second := newWorkspace(t, ctx, pool, "second@example.com")
	o2 := order(second.ID)
	if err := repo.CancelOrder(ctx, second.ID, o2.ID); err != nil {
		t.Fatal(err)
	}
	if got := offer(second.ID); !got.Eligible {
		t.Errorf("after cancelling: %+v", got)
	}

	// More than a week after sign-up: the regular first-year price.
	late := newWorkspace(t, ctx, pool, "late@example.com")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET created_at = now() - interval '8 days' WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}
	if got := offer(late.ID); !got.Eligible || got.FeeCents != domain.FirstYearFeeCents || !got.SignupPriceEnds.IsZero() {
		t.Errorf("after the first week: %+v", got)
	}
	if o := order(late.ID); !o.LaunchOffer || o.StartFeeCents != domain.FirstYearFeeCents {
		t.Errorf("late order %+v, want the first year at $169", o)
	}

	// No limit: many businesses can each claim their first year.
	for i := 0; i < 120; i++ {
		if o := order(newWorkspace(t, ctx, pool, fmt.Sprintf("b%d@example.com", i)).ID); !o.LaunchOffer {
			t.Fatalf("business %d did not get its first year: %+v", i, o)
		}
	}
}
