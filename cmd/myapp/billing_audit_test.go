package main

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/billing"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Subscription audit (#542), the critical path as one repeatable check.
// Two businesses share one login. Card events arrive duplicated, late and
// out of order, and an in-person plan lapses and is renewed late. At each
// step the stored plan, the effective access and the server-side
// entitlement (#730) must agree, each business must change only through
// its own events, and cancelling billing must never delete records.
// docs/billing-audit.md records expected against observed for each step.
func TestSubscriptionLifecycleAudit(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_billing_audit")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	subs := repository.NewSubscriptionRepository(repos)
	stripe := &fakeStripe{subs: map[string]billing.Subscription{}, prices: map[string]billing.Price{
		"price_test": stripePrice("price_test", 6900, "month"),
	}, openCustomers: map[string]bool{}}
	svc := services.NewBillingService(subs, stripe, services.BillingConfig{
		PriceID: "price_test", WebhookSecret: testWebhookSecret, BaseURL: "https://app.test/",
	})
	ents := services.NewEntitlementService(repository.NewEntitlementRepository(repos))

	// One login owns business A and is also an owner of business B.
	a := newAccount(t, ctx, pool, "audit-owner@example.test")
	b := newAccount(t, ctx, pool, "audit-partner@example.test")
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, b.Workspace.ID, a.User.ID); err != nil {
		t.Fatal(err)
	}
	// Past the complimentary month, so only plans decide access.
	pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 day'`)
	pool.Exec(ctx, `UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 day'`)
	for ws, cus := range map[int]string{a.Workspace.ID: "cus_a", b.Workspace.ID: "cus_b"} {
		if err := subs.SetStripeCustomer(ctx, ws, cus); err != nil {
			t.Fatal(err)
		}
	}
	// Records that must survive every billing change.
	pool.Exec(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
		VALUES ($1, 'Kept', 'Record', 'Clerk', 'kept@audit.test', 'active', 20, 'hourly')`, a.Workspace.ID)

	card := func(id, customer string, ws int, status string) {
		s := billing.Subscription{ID: id, Customer: customer, Status: status}
		s.Metadata.WorkspaceID = strconv.Itoa(ws)
		s.Items.Data = []billing.SubscriptionItem{{Price: stripe.prices["price_test"], Quantity: 1}}
		stripe.subs[id] = s
	}
	event := func(id, typ, subID string) error {
		t.Helper()
		obj, _ := json.Marshal(map[string]string{"id": subID})
		payload, _ := json.Marshal(map[string]any{"id": id, "type": typ, "data": map[string]json.RawMessage{"object": obj}})
		return svc.HandleWebhook(ctx, payload, billing.Sign(payload, testWebhookSecret, time.Now()))
	}
	type state struct {
		status string
		tier   domain.Tier
	}
	observe := func(acct domain.Account) state {
		t.Helper()
		sub, err := svc.Subscription(ctx, acct.Workspace.ID)
		if err != nil {
			t.Fatal(err)
		}
		ws := *acct.Workspace
		ws.Subscription = sub
		e, err := ents.For(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		if !sub.CanWrite(time.Now()) {
			t.Errorf("workspace %d: manual work must always save (Free forever)", ws.ID)
		}
		return state{sub.Status, e.Tier}
	}
	step := func(name string, wantA, wantB state) {
		t.Helper()
		if got := observe(a); got != wantA {
			t.Errorf("%s: business A %+v, want %+v", name, got, wantA)
		}
		if got := observe(b); got != wantB {
			t.Errorf("%s: business B %+v, want %+v", name, got, wantB)
		}
	}
	paid := state{domain.SubActive, domain.TierIntelligent}
	due := state{domain.SubPastDue, domain.TierIntelligent}
	free := state{domain.SubCanceled, domain.TierFree}
	trialOver := state{domain.SubTrialing, domain.TierFree}

	step("1 both on Free after the month", trialOver, trialOver)

	card("sub_a", "cus_a", a.Workspace.ID, "active")
	if err := event("evt_a1", "customer.subscription.created", "sub_a"); err != nil {
		t.Fatal(err)
	}
	step("2 A subscribes; B is independent", paid, trialOver)

	card("sub_b", "cus_b", b.Workspace.ID, "active")
	event("evt_b1", "customer.subscription.created", "sub_b")
	card("sub_b", "cus_b", b.Workspace.ID, "past_due")
	event("evt_b2", "customer.subscription.updated", "sub_b")
	step("3 B's payment fails: grace for B only", paid, due)

	// A replay of B's first event, while Stripe still says past due, and
	// a duplicate of the failure: applied once, nothing moves.
	event("evt_b1", "customer.subscription.created", "sub_b")
	event("evt_b2", "customer.subscription.updated", "sub_b")
	step("4 duplicates change nothing", paid, due)

	card("sub_b", "cus_b", b.Workspace.ID, "active")
	event("evt_b3", "customer.subscription.updated", "sub_b")
	step("5 B's payment recovers", paid, paid)

	card("sub_a", "cus_a", a.Workspace.ID, "canceled")
	event("evt_a2", "customer.subscription.deleted", "sub_a")
	step("6 A cancels: back to Free", free, paid)

	// Late and out-of-order events for the canceled subscription, with new
	// event IDs: Stripe's current state wins, so A stays canceled.
	event("evt_a_late_update", "customer.subscription.updated", "sub_a")
	event("evt_a_late_create", "customer.subscription.created", "sub_a")
	event("evt_a_late_checkout", "checkout.session.completed", "")
	step("7 late events after cancellation apply nothing", free, paid)

	// Cancelling billing is not deleting the business.
	var kept, members int
	pool.QueryRow(ctx, `SELECT count(*) FROM staff WHERE workspace_id = $1`, a.Workspace.ID).Scan(&kept)
	pool.QueryRow(ctx, `SELECT count(*) FROM workspace_members WHERE user_id = $1`, a.User.ID).Scan(&members)
	if kept != 1 || members != 2 {
		t.Errorf("8 cancellation removed records: staff %d, memberships %d", kept, members)
	}

	// Safe reactivation: a new subscription on the same customer.
	card("sub_a2", "cus_a", a.Workspace.ID, "active")
	event("evt_a3", "customer.subscription.created", "sub_a2")
	step("9 A resubscribes", paid, paid)

	// A subscription claiming the other business in its metadata is
	// ignored: one business's payment never upgrades another.
	stripe.subs["sub_cross"] = func() billing.Subscription {
		s := stripe.subs["sub_a2"]
		s.ID = "sub_cross"
		s.Customer = "cus_b"
		s.Metadata.WorkspaceID = strconv.Itoa(a.Workspace.ID)
		return s
	}()
	card("sub_b", "cus_b", b.Workspace.ID, "canceled")
	event("evt_b4", "customer.subscription.deleted", "sub_b")
	event("evt_cross", "customer.subscription.created", "sub_cross")
	step("10 cross-business metadata is ignored", paid, free)

	// In person: paid, grace once, lapsed, then a late renewal counts from
	// today, not from the old paid-through date. Intelligent is ordered
	// under its stored plan key, "standard" ($69/month, domain.PlanTier):
	// that is the key an in-person order can place today, and #639 keeps
	// "intelligent" as an alias that stores "standard".
	c := newAccount(t, ctx, pool, "audit-inperson@example.test")
	c.Role = domain.RoleOwner
	order := func() {
		t.Helper()
		o, err := svc.PlaceOrder(ctx, c, services.OrderInput{Plan: domain.PlanStandard, Locations: 1, ContactName: "Cy"})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.ActivateOrder(ctx, domain.User{Email: "staff@aumkeeper.test"}, o.ID, 1, domain.BillingMonth); err != nil {
			t.Fatal(err)
		}
	}
	pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 day' WHERE workspace_id = $1`, c.Workspace.ID)
	order()
	if got := observe(c); got != paid {
		t.Errorf("11 in-person activation: %+v", got)
	}
	pool.Exec(ctx, `UPDATE subscriptions SET paid_through = CURRENT_DATE - 3 WHERE workspace_id = $1`, c.Workspace.ID)
	if got := observe(c); got != due {
		t.Errorf("12 in-person grace: %+v", got)
	}
	pool.Exec(ctx, `UPDATE subscriptions SET paid_through = CURRENT_DATE - 20 WHERE workspace_id = $1`, c.Workspace.ID)
	if got := observe(c); got != free {
		t.Errorf("13 in-person lapsed: %+v", got)
	}
	order()
	var through time.Time
	pool.QueryRow(ctx, `SELECT paid_through FROM subscriptions WHERE workspace_id = $1`, c.Workspace.ID).Scan(&through)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if got := observe(c); got != paid || through.Before(today.AddDate(0, 0, 27)) {
		t.Errorf("14 late renewal: %+v, paid through %s (must count from today)", got, through.Format(time.DateOnly))
	}

	// A lapsed in-person plan does not block a later card subscription.
	pool.Exec(ctx, `UPDATE subscriptions SET paid_through = CURRENT_DATE - 20 WHERE workspace_id = $1`, c.Workspace.ID)
	if err := subs.SetStripeCustomer(ctx, c.Workspace.ID, "cus_c"); err != nil {
		t.Fatal(err)
	}
	card("sub_c", "cus_c", c.Workspace.ID, "active")
	if err := event("evt_c1", "customer.subscription.created", "sub_c"); err != nil {
		t.Fatal(err)
	}
	if got := observe(c); got != paid {
		t.Errorf("15 card after a lapsed in-person plan: %+v", got)
	}
}
