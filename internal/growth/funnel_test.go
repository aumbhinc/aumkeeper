package growth_test

// The visit-to-paying funnel (#939): each stage is counted from its own
// records, and only inside the report window. The database test runs in a
// transaction that is rolled back, dated far in the future so no other data
// falls in its window. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	migrations "aumkeeper/db"
	"aumkeeper/internal/growth"
)

func TestFunnelStagesAndRates(t *testing.T) {
	f := growth.Summarize([]growth.PathRow{
		{Path: "home", Visits: 150, Workspaces: 6, FirstSales: 3, PlansActivated: 1},
		{Path: "sale-demo", Visits: 50, Workspaces: 4, FirstSales: 2, PlansActivated: 1},
	}, 20)
	if want := (growth.Funnel{Visits: 200, Signups: 20, Businesses: 10, FirstSales: 5, Paying: 2}); f != want {
		t.Fatalf("Summarize = %+v, want %+v", f, want)
	}
	got := f.Stages()
	want := []growth.FunnelStage{
		{Name: "Visits", Count: 200},
		{Name: "Sign-ups", Count: 20, Rate: 10, HasRate: true},
		{Name: "Businesses set up", Count: 10, Rate: 50, HasRate: true},
		{Name: "First paid sale", Count: 5, Rate: 50, HasRate: true},
		{Name: "Paying businesses", Count: 2, Rate: 40, HasRate: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Stages = %+v\nwant %+v", got, want)
	}
	if s := (growth.Funnel{}).Stages(); s[1].Rate != 0 || !s[1].HasRate {
		t.Fatalf("empty funnel must not divide by zero: %+v", s)
	}
}

func TestFunnelReportCountsEachStage(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	now := time.Date(2099, 6, 30, 12, 0, 0, 0, time.UTC)
	in := now.AddDate(0, 0, -1)   // inside the 30-day window
	out := now.AddDate(0, 0, -45) // before it
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	user := func(email string, at time.Time) int64 {
		t.Helper()
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO users (email, created_at) VALUES ($1, $2) RETURNING id`, email, at).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	business := func(owner int64, name string, at time.Time) int64 {
		t.Helper()
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ($1, $2) RETURNING id`, name, owner).Scan(&id); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, id, owner)
		exec(`INSERT INTO growth_conversion_events (workspace_id, event_type, occurred_at, entry_path) VALUES ($1, 'workspace_created', $2, 'home')`, id, at)
		return id
	}

	// Visits: two entry paths in the window, one day before it.
	exec(`INSERT INTO growth_journey_counts (day, entry_path, event_type, events) VALUES ($1, 'home', 'landing_entry', 10), ($1, 'sale-demo', 'landing_entry', 5), ($1, 'home', 'demo_completed', 3), ($2, 'home', 'landing_entry', 100)`, in, out)

	// Sign-ups: three people in the window, one before it, and one
	// teammate who only joined by invitation.
	ana, ben := user("funnel-ana@example.test", in), user("funnel-ben@example.test", in)
	user("funnel-cy@example.test", in) // signed up, no business yet
	old := user("funnel-old@example.test", out)
	invited := user("funnel-invited@example.test", in)

	// Businesses: two in the window; one has sold and pays. One set up
	// before the window is not part of the cohort.
	wsAna := business(ana, "Funnel Ana", in)
	business(ben, "Funnel Ben", in)
	wsOld := business(old, "Funnel Old", out)
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, wsAna, invited)
	exec(`INSERT INTO growth_conversion_events (workspace_id, event_type, occurred_at) VALUES ($1, 'first_paid_sale', $2), ($1, 'in_person_plan_activated', $2)`, wsAna, in)
	exec(`INSERT INTO growth_conversion_events (workspace_id, event_type, occurred_at) VALUES ($1, 'first_paid_sale', $2), ($1, 'in_person_plan_activated', $2)`, wsOld, in)

	got, err := growth.FunnelReport(ctx, tx, now)
	if err != nil {
		t.Fatal(err)
	}
	want := growth.Funnel{Visits: 15, Signups: 3, Businesses: 2, FirstSales: 1, Paying: 1}
	if got != want {
		t.Fatalf("FunnelReport = %+v, want %+v", got, want)
	}
}
