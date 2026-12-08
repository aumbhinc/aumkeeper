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
	exec(`UPDATE subscriptions SET status = 'active', plan = 'specialist', locations = 2, payment_method = 'in_person' WHERE workspace_id = $1`, paying.ID)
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
	if o.MonthlyCents != 400000 {
		t.Errorf("monthly %d, want 400000 (Specialist × 2)", o.MonthlyCents)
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
