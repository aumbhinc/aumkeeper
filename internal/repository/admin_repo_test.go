package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The admin overview counts every workspace by stage, prices active
// plans, and finds people who started signing up but didn't finish,
// leaving out people who only joined by invitation.
func TestAdminOverview(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE plan_orders, feedback, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	trial := newWorkspace(t, ctx, pool, "trial@example.com")
	paying := newWorkspace(t, ctx, pool, "paying@example.com")
	ended := newWorkspace(t, ctx, pool, "ended@example.com")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE subscriptions SET status = 'active', plan = 'specialist', locations = 2, payment_method = 'in_person',
	      billing_interval = 'week', unit_price_cents = 50000 WHERE workspace_id = $1`, paying.ID)
	exec(`UPDATE subscriptions SET trial_ends_at = NOW() - INTERVAL '1 day' WHERE workspace_id = $1`, ended.ID)
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity) VALUES ($1, 'A', 'A', 1, 1)`, trial.ID)
	exec(`INSERT INTO plan_orders (workspace_id, plan, contact_name) VALUES ($1, 'standard', 'Ann')`, trial.ID)

	accounts := NewAccountRepository(New(pool))
	if _, err := accounts.UpsertUser(ctx, "neverclicked@example.com"); err != nil {
		t.Fatal(err)
	}
	clicked, err := accounts.UpsertUser(ctx, "clicked@example.com")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE users SET email_verified_at = NOW() WHERE id = $1`, clicked.ID)
	invited, err := accounts.UpsertUser(ctx, "invited@example.com")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, trial.ID, invited.ID)

	now := time.Now()
	o, err := NewAdminRepository(New(pool)).Overview(ctx, now, now.Add(-30*24*time.Hour), "America/Los_Angeles", 500)
	if err != nil {
		t.Fatal(err)
	}
	if o.Businesses != 3 || o.Trialing != 1 || o.TrialEnded != 1 || o.PayingInPerson != 1 || o.PayingCard != 0 {
		t.Errorf("counts %+v", o)
	}
	if o.MonthlyCents != 433333 {
		t.Errorf("monthly %d, want 433333 (Specialist × 2 × 52 / 12)", o.MonthlyCents)
	}
	if o.OpenOrders != 1 {
		t.Errorf("open orders %d", o.OpenOrders)
	}
	// 3 owners + 2 stuck; the invited member isn't a sign-up.
	if o.Funnel.Requested != 5 || o.Funnel.SetUp != 3 {
		t.Errorf("funnel %+v", o.Funnel)
	}
	if len(o.Stuck) != 2 || o.Stuck[0].Email != "clicked@example.com" || !o.Stuck[0].Verified || o.Stuck[1].Verified {
		t.Errorf("stuck %+v", o.Stuck)
	}
	total := 0
	for _, d := range o.SignupsByDay {
		total += d.Count
	}
	if total != 3 {
		t.Errorf("sign-ups by day total %d, want 3", total)
	}
	if len(o.Recent) != 3 || o.Recent[0].ID != ended.ID {
		t.Fatalf("recent %d, first %d", len(o.Recent), o.Recent[0].ID)
	}
	for _, b := range o.Recent {
		if b.ID == trial.ID && (b.Products != 1 || b.Members != 2 || b.OwnerEmail != "trial@example.com") {
			t.Errorf("trial business %+v", b)
		}
	}
}

// Activation steps are read from each business's own records, grouped by
// the week the business was set up.
func TestAdminActivation(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE plan_orders, feedback, invitations, order_items, orders, products, customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	busy := newWorkspace(t, ctx, pool, "busy@example.com")
	idle := newWorkspace(t, ctx, pool, "idle@example.com")
	paidInPerson := newWorkspace(t, ctx, pool, "inperson@example.com")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Ana', 'Ruiz', 'Cashier', 'ana@example.com', 'active') RETURNING id`, busy.ID).Scan(&staffID); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO tasks (workspace_id, staff_id, title) VALUES ($1, $2, 'Open the store')`, busy.ID, staffID)
	exec(`INSERT INTO tasks (workspace_id, title) VALUES ($1, 'Unassigned')`, idle.ID)
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity) VALUES ($1, 'A', 'A', 1, 1)`, busy.ID)
	exec(`UPDATE subscriptions SET status = 'active', stripe_subscription_id = 'sub_1' WHERE workspace_id = $1`, busy.ID)
	exec(`INSERT INTO plan_orders (workspace_id, plan, contact_name, status, activated_at) VALUES ($1, 'standard', 'Ann', 'activated', NOW())`, paidInPerson.ID)

	repo := NewAdminRepository(New(pool))
	cohorts, err := repo.Activation(ctx, time.Now().Add(-14*24*time.Hour), "America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	signedUp, reached := 0, [6]int{}
	for _, c := range cohorts {
		signedUp += c.SignedUp
		for i, n := range c.Reached {
			reached[i] += n
		}
		if c.WeekStart.Weekday() != time.Monday {
			t.Errorf("week %v does not start on Monday", c.WeekStart)
		}
	}
	// staff, assigned task, rated, product, order, paid
	if signedUp != 3 || reached != [6]int{1, 1, 0, 1, 0, 2} {
		t.Errorf("signed up %d, reached %v", signedUp, reached)
	}

	o, err := repo.Overview(ctx, time.Now(), time.Now().Add(-30*24*time.Hour), "America/Los_Angeles", 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range o.Recent {
		switch b.ID {
		case busy.ID:
			if b.Activation.Done() != 4 || b.Activation[2] || b.Activation[4] {
				t.Errorf("busy %v", b.Activation)
			}
		case idle.ID:
			if b.Activation.Done() != 0 {
				t.Errorf("idle %v (an unassigned task is not the step)", b.Activation)
			}
		case paidInPerson.ID:
			if !b.Activation[5] || b.Activation.Done() != 1 {
				t.Errorf("in person %v", b.Activation)
			}
		}
	}
}
