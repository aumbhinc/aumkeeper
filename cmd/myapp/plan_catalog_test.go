package main

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Free to paid by manual invoice / in-person payment (#639), consistent
// with the entitlement rules of #730: an Intelligent order is stored on the
// existing "standard" key, activation gives Intelligent even after the
// complimentary month, Free businesses are counted apart from paying ones,
// and normalized MRR counts the plan.
func TestIntelligentOrderActivationEntitles(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_plan_catalog")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	billingSvc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{})
	ents := services.NewEntitlementService(repository.NewEntitlementRepository(repos))
	entitlement := func(acct domain.Account) domain.Entitlement {
		t.Helper()
		sub, err := billingSvc.Subscription(ctx, acct.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *acct.Workspace
		ws.Subscription = sub
		e, err := ents.For(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}

	shop := newAccount(t, ctx, pool, "catalog-shop@example.test")
	shop.Role = domain.RoleOwner
	free := newAccount(t, ctx, pool, "catalog-free@example.test")
	// Both businesses are past their complimentary month and their trial.
	pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 day'`)
	pool.Exec(ctx, `UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 day'`)
	if e := entitlement(shop); e.Tier != domain.TierFree {
		t.Fatalf("before ordering: %+v", e)
	}

	o, err := billingSvc.PlaceOrder(ctx, shop, services.OrderInput{Plan: domain.PlanIntelligent, Locations: 1, ContactName: "Ann"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Plan != domain.PlanStandard || o.Rate != (domain.BillingRate{UnitCents: 6900, Interval: domain.BillingMonth}) {
		t.Fatalf("Intelligent order stored as %q at %+v", o.Plan, o.Rate)
	}
	if e := entitlement(shop); e.Tier != domain.TierFree {
		t.Fatalf("an unpaid order must not entitle: %+v", e)
	}
	if _, _, err := billingSvc.ActivateOrder(ctx, domain.User{Email: "staff@aumkeeper.test"}, o.ID, 1, domain.BillingMonth); err != nil {
		t.Fatal(err)
	}
	if e := entitlement(shop); e.Tier != domain.TierIntelligent || e.Source != domain.SourcePlan {
		t.Fatalf("after activation: %+v", e)
	}
	// The other business is untouched by this one's plan.
	if e := entitlement(free); e.Tier != domain.TierFree {
		t.Fatalf("other business: %+v", e)
	}

	o2, err := repository.NewAdminRepository(repos).Overview(ctx, time.Now(), time.Now().AddDate(0, 0, -30), "UTC", 10)
	if err != nil {
		t.Fatal(err)
	}
	if o2.PayingInPerson != 1 || o2.Free != 1 || o2.MonthlyCents != 6900 {
		t.Fatalf("overview: paying in person %d, free %d, MRR %d", o2.PayingInPerson, o2.Free, o2.MonthlyCents)
	}
}
