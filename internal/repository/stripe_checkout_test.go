package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStripeCheckoutAndEventRetries(t *testing.T) {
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
	now := time.Now().UTC()
	suffix := fmt.Sprint(now.UnixNano())
	ws := newWorkspace(t, ctx, pool, "stripe-retry-"+suffix+"@example.test")
	customer, eventID := "cus_stripe_retry_"+suffix, "evt_stripe_retry_"+suffix
	repo := NewSubscriptionRepository(New(pool))
	if err := repo.SetStripeCustomer(ctx, ws.ID, customer); err != nil {
		t.Fatal(err)
	}

	type reservation struct {
		attempt StripeCheckoutAttempt
		err     error
	}
	reservations := make(chan reservation, 2)
	for range 2 {
		go func() {
			attempt, err := repo.ReserveStripeCheckout(ctx, ws.ID, "price_week", 2, now)
			reservations <- reservation{attempt, err}
		}()
	}
	first, second := <-reservations, <-reservations
	if first.err != nil || second.err != nil || first.attempt.ID == 0 || first.attempt != second.attempt {
		t.Fatalf("concurrent checkout attempts: %+v, %+v", first, second)
	}
	if _, err := repo.ReserveStripeCheckout(ctx, ws.ID, "price_week", 3, now); !errors.Is(err, ErrStripeCheckoutPending) {
		t.Fatalf("second quantity before expiry: %v", err)
	}
	next, err := repo.ReserveStripeCheckout(ctx, ws.ID, "price_week", 3, now.Add(2*time.Hour))
	if err != nil || next.ID == first.attempt.ID {
		t.Fatalf("renewed checkout: %+v %v", next, err)
	}

	apply := func(store StripeEventStore) error {
		id, sub, err := store.LockCustomer(ctx, customer)
		if err != nil {
			return err
		}
		sub.Status, sub.Plan, sub.StripeSubscriptionID = domain.SubActive, domain.PlanSpecialist, "sub_retry"
		sub.Rate = domain.BillingRate{UnitCents: 50000, Interval: domain.BillingWeek}
		sub.Locations = 3
		return store.SaveSubscription(ctx, id, sub)
	}
	// An error after the database update still rolls back the entitlement,
	// event receipt and consumed checkout together.
	interrupted := errors.New("simulated failure after update")
	err = repo.ProcessStripeEvent(ctx, eventID, "customer.subscription.updated", "sub_retry", func(store StripeEventStore) error {
		if err := apply(store); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("interrupted event: %v", err)
	}
	if sub, err := repo.Get(ctx, ws.ID); err != nil || sub.Status != domain.SubTrialing {
		t.Fatalf("rolled-back subscription: %+v %v", sub, err)
	}
	if attempt, err := repo.ReserveStripeCheckout(ctx, ws.ID, "price_week", 3, now.Add(2*time.Hour)); err != nil || attempt != next {
		t.Fatalf("rolled-back checkout: %+v %v", attempt, err)
	}

	var applied atomic.Int32
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- repo.ProcessStripeEvent(ctx, eventID, "customer.subscription.updated", "sub_retry", func(store StripeEventStore) error {
				applied.Add(1)
				return apply(store)
			})
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	sub, err := repo.Get(ctx, ws.ID)
	if err != nil || applied.Load() != 1 || sub.Status != domain.SubActive || sub.Locations != 3 {
		t.Fatalf("retried subscription: %+v applies=%d error=%v", sub, applied.Load(), err)
	}
	if _, err := repo.ReserveStripeCheckout(ctx, ws.ID, "price_week", 3, now.Add(2*time.Hour)); !errors.Is(err, ErrStripeSubscriptionOpen) {
		t.Fatalf("checkout after successful subscription: %v", err)
	}
}
