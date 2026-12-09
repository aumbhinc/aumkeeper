package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/lifecycle"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Only trials that never paid, inside the reminder or follow-up window,
// and not yet emailed are due; a claim makes each email go out once.
func TestTrialEmailStore(t *testing.T) {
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
	endsIn := func(email string, d time.Duration) int {
		t.Helper()
		ws := newWorkspace(t, ctx, pool, email)
		exec(`UPDATE subscriptions SET trial_ends_at = NOW() + $2::interval WHERE workspace_id = $1`, ws.ID, pgInterval(d))
		return ws.ID
	}
	day := 24 * time.Hour
	ending := endsIn("ending@example.com", 2*day)
	ended := endsIn("ended@example.com", -day)
	endsIn("old@example.com", -10*day)
	endsIn("fresh@example.com", 10*day)
	paid := endsIn("paid@example.com", day)
	exec(`UPDATE subscriptions SET status = 'active', stripe_subscription_id = 'sub_1' WHERE workspace_id = $1`, paid)
	inPerson := endsIn("inperson@example.com", day)
	exec(`INSERT INTO plan_orders (workspace_id, plan, contact_name) VALUES ($1, 'standard', 'Ann')`, inPerson)
	exec(`INSERT INTO products (workspace_id, sku, name, price, stock_quantity) VALUES ($1, 'A', 'A', 1, 1)`, ending)

	store := NewTrialEmailStore(New(pool))
	due, err := store.DueTrialEmails(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].WorkspaceID != ended || due[0].Kind != lifecycle.KindTrialEnded ||
		due[1].WorkspaceID != ending || due[1].Kind != lifecycle.KindTrialEnding || due[1].OwnerEmail != "ending@example.com" {
		t.Fatalf("due %+v", due)
	}
	if !due[1].Activation[3] || due[1].Activation.Done() != 1 {
		t.Errorf("activation %v, want only 'added a product'", due[1].Activation)
	}

	ok, err := store.ClaimTrialEmail(ctx, ending, lifecycle.KindTrialEnding)
	if err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	if ok, _ := store.ClaimTrialEmail(ctx, ending, lifecycle.KindTrialEnding); ok {
		t.Fatal("second claim (another machine) must lose")
	}
	due, _ = store.DueTrialEmails(ctx, time.Now())
	if len(due) != 1 || due[0].WorkspaceID != ended {
		t.Fatalf("after claim, due %+v", due)
	}
	if err := store.ReleaseTrialEmail(ctx, ending, lifecycle.KindTrialEnding); err != nil {
		t.Fatal(err)
	}
	if due, _ = store.DueTrialEmails(ctx, time.Now()); len(due) != 2 {
		t.Fatalf("a released claim is due again, got %d", len(due))
	}
}
