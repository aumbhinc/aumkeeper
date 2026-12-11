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

// The launch offer: a one-time start fee buys the first year of Standard,
// for the first LaunchOfferSpots businesses that never paid before; then
// orders fall back to the normal monthly plan.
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

	first := newWorkspace(t, ctx, pool, "first@example.com")
	if got := offer(first.ID); got != (domain.LaunchOffer{SpotsLeft: domain.LaunchOfferSpots, Eligible: true}) {
		t.Fatalf("new trial: %+v", got)
	}
	o := order(first.ID)
	if !o.LaunchOffer || o.StartFeeCents != domain.LaunchOfferFeeCents {
		t.Fatalf("first order %+v, want the launch offer", o)
	}
	if got := offer(first.ID); got.Eligible || got.SpotsLeft != domain.LaunchOfferSpots-1 {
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
		t.Errorf("renewal %+v must not be a launch offer", o)
	}

	// A cancelled claim frees its spot.
	second := newWorkspace(t, ctx, pool, "second@example.com")
	o2 := order(second.ID)
	if err := repo.CancelOrder(ctx, second.ID, o2.ID); err != nil {
		t.Fatal(err)
	}
	if got := offer(second.ID); !got.Eligible || got.SpotsLeft != domain.LaunchOfferSpots-1 {
		t.Errorf("after cancelling: %+v", got)
	}

	// Fill the remaining spots; the next business gets a normal order.
	for i := 0; i < domain.LaunchOfferSpots-1; i++ {
		order(newWorkspace(t, ctx, pool, fmt.Sprintf("b%d@example.com", i)).ID)
	}
	late := newWorkspace(t, ctx, pool, "late@example.com")
	if got := offer(late.ID); got.Eligible || got.SpotsLeft != 0 {
		t.Errorf("sold out: %+v", got)
	}
	if o := order(late.ID); o.LaunchOffer {
		t.Errorf("order after the offer sold out: %+v", o)
	}
}
