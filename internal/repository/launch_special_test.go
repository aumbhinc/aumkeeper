package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The launch special gives new workspaces and existing unpaid trials the
// same end date, leaves paid and Stripe-managed plans alone, and is safe to
// run on every machine at every start.
func TestLaunchSpecial(t *testing.T) {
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
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	trialEnd := func(wsID int) time.Time {
		t.Helper()
		var end time.Time
		if err := pool.QueryRow(ctx, `SELECT trial_ends_at FROM subscriptions WHERE workspace_id = $1`, wsID).Scan(&end); err != nil {
			t.Fatal(err)
		}
		return end
	}
	day := 24 * time.Hour

	// Before the special: normal 14-day trials, some already over.
	saved := domain.LaunchFreeUntil
	t.Cleanup(func() { domain.LaunchFreeUntil = saved })
	domain.LaunchFreeUntil = time.Time{}
	active := newWorkspace(t, ctx, pool, "active@example.com")
	expired := newWorkspace(t, ctx, pool, "expired@example.com")
	exec(`UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '5 days' WHERE workspace_id = $1`, expired.ID)
	paid := newWorkspace(t, ctx, pool, "paid@example.com")
	exec(`UPDATE subscriptions SET status = 'active', payment_method = 'in_person', paid_through = CURRENT_DATE + 30 WHERE workspace_id = $1`, paid.ID)
	stripe := newWorkspace(t, ctx, pool, "stripe@example.com")
	exec(`UPDATE subscriptions SET stripe_subscription_id = 'sub_1' WHERE workspace_id = $1`, stripe.ID)
	stripeEnd, paidEnd := trialEnd(stripe.ID), trialEnd(paid.ID)

	until := time.Now().Add(90 * day).Truncate(time.Second)
	domain.LaunchFreeUntil = until

	// New sign-ups during the special run free until its end.
	fresh := newWorkspace(t, ctx, pool, "fresh@example.com")
	if fresh.Subscription.TrialEndsAt != until {
		t.Errorf("new workspace returned trial end %v, want %v", fresh.Subscription.TrialEndsAt, until)
	}
	if got := trialEnd(fresh.ID); !got.Equal(until) {
		t.Errorf("new workspace stored trial end %v, want %v", got, until)
	}

	auditCount := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_events
			WHERE workspace_id = $1 AND action = 'update' AND 'trial end' = ANY(fields)`, expired.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	auditedBefore := auditCount()

	n, err := ExtendTrialsForLaunch(ctx, New(pool), until)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("extended %d trials, want 2 (active and expired)", n)
	}
	for _, ws := range []domain.Workspace{active, expired} {
		if got := trialEnd(ws.ID); !got.Equal(until) {
			t.Errorf("%s: trial ends %v, want %v", ws.Name, got, until)
		}
	}
	if got := trialEnd(stripe.ID); !got.Equal(stripeEnd) {
		t.Errorf("Stripe-managed trial changed to %v", got)
	}
	if got := trialEnd(paid.ID); !got.Equal(paidEnd) {
		t.Errorf("paid plan's trial end changed to %v", got)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM subscriptions WHERE workspace_id = $1`, paid.ID).Scan(&status); err != nil || status != "active" {
		t.Errorf("paid plan status %q (%v), want active", status, err)
	}

	// Another machine starting up changes nothing.
	if n, err := ExtendTrialsForLaunch(ctx, New(pool), until); err != nil || n != 0 {
		t.Errorf("second run extended %d (%v), want 0", n, err)
	}

	// The extension shows once in the workspace's audit history.
	if got := auditCount() - auditedBefore; got != 1 {
		t.Errorf("%d audit events for the extension, want 1", got)
	}
}
