package repository

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/domain"
)

// The AI economics report (#1093) counts what the caps count (settled
// cost, or a fresh reservation), only in the UTC month, sets each
// business's cost against its active plan revenue, and counts calls made
// again within a minute as repeats.
func TestAIEconomics(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE ai_spend_events, plan_orders, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	intelligent := newWorkspace(t, ctx, pool, "intelligent@example.com")
	specialist := newWorkspace(t, ctx, pool, "specialist@example.com")
	free := newWorkspace(t, ctx, pool, "free@example.com")
	lapsed := newWorkspace(t, ctx, pool, "lapsed@example.com")
	quiet := newWorkspace(t, ctx, pool, "quiet@example.com")

	// A fixed instant, so the test reads the same on any day it runs.
	now := time.Date(2026, time.November, 11, 12, 0, 0, 0, time.UTC)
	exec(`UPDATE subscriptions SET status = 'active', plan = 'standard', payment_method = 'in_person',
	      billing_interval = 'month', unit_price_cents = 6900, paid_through = $2 WHERE workspace_id = $1`,
		intelligent.ID, now.AddDate(0, 1, 0))
	exec(`UPDATE subscriptions SET status = 'active', plan = 'specialist', locations = 2, payment_method = 'in_person',
	      billing_interval = 'week', unit_price_cents = 69000, paid_through = $2 WHERE workspace_id = $1`,
		specialist.ID, now.AddDate(0, 0, 7))
	// Paid days ended a month ago: past due then canceled, so no revenue.
	exec(`UPDATE subscriptions SET status = 'active', plan = 'standard', payment_method = 'in_person',
	      billing_interval = 'month', unit_price_cents = 6900, paid_through = $2 WHERE workspace_id = $1`,
		lapsed.ID, now.AddDate(0, -1, 0))
	// Pays but makes no AI calls: in revenue, not in the business list.
	exec(`UPDATE subscriptions SET status = 'active', plan = 'standard', payment_method = 'in_person',
	      billing_interval = 'month', unit_price_cents = 6900, paid_through = $2 WHERE workspace_id = $1`,
		quiet.ID, now.AddDate(0, 1, 0))

	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return monthStart.Add(d) }
	add := func(ws any, feature, model, status string, reserved, cost int64, when time.Time) {
		t.Helper()
		exec(`INSERT INTO ai_spend_events (workspace_id, feature, model, status, reserved_millicents, cost_millicents, created_at)
		      VALUES ($1, $2, $3, $4, $5, $6, $7)`, ws, feature, model, status, reserved, cost, when)
	}
	// Intelligent: two drafts 30 s apart (one repeat), one 5 minutes later.
	add(intelligent.ID, "aum", "m-big", "settled", 9000, 1_000_000, at(time.Hour))
	add(intelligent.ID, "aum", "m-big", "settled", 9000, 400_000, at(time.Hour+30*time.Second))
	add(intelligent.ID, "aum", "m-big", "settled", 9000, 100, at(time.Hour+5*time.Minute))
	add(intelligent.ID, "aum", "m-big", "released", 9000, 0, at(time.Hour+6*time.Minute))
	// A crash left a reservation unsettled long ago: still a call, but its
	// cost no longer counts.
	add(intelligent.ID, "aum", "m-big", "reserved", 777_000, 0, at(2*time.Hour))
	// Last month, and after the report's instant: outside the report.
	add(intelligent.ID, "aum", "m-big", "settled", 1, 5_000_000, now.Add(time.Hour))
	add(intelligent.ID, "aum", "m-big", "settled", 1, 5_000_000, monthStart.Add(-time.Hour))
	// Specialist: one product photo.
	add(specialist.ID, "product_photo", "m-small", "settled", 1, 2_500, at(3*time.Hour))
	// Free and lapsed pay nothing.
	add(free.ID, "aum", "m-big", "settled", 1, 50_000, at(4*time.Hour))
	add(lapsed.ID, "aum", "m-big", "settled", 1, 10_000, at(4*time.Hour))
	// The website helper: no business; two calls 10 s apart.
	add(nil, "public", "m-small", "settled", 1, 300, at(5*time.Hour))
	add(nil, "public", "m-small", "settled", 1, 300, at(5*time.Hour+10*time.Second))
	// A reservation still in flight counts at its reserved amount.
	add(specialist.ID, "product_photo", "m-small", "reserved", 4_000, 0, now.Add(-time.Minute))

	e, err := NewAdminRepository(New(pool)).AIEconomics(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if !e.MonthStart.Equal(monthStart) {
		t.Errorf("month %v, want %v", e.MonthStart, monthStart)
	}
	// $69 + $69 (quiet) + $690 × 2 locations × 52 / 12 = $5,980.
	if e.RevenueCents != 6900+6900+598000 || e.PayingBusinesses != 3 {
		t.Errorf("revenue %d from %d, want %d from 3", e.RevenueCents, e.PayingBusinesses, 6900+6900+598000)
	}
	wantBiz := []domain.AIBusinessCost{
		{WorkspaceID: intelligent.ID, Name: intelligent.Name, Plan: "standard", Calls: 4, Millicents: 1_400_100, RevenueCents: 6900},
		{WorkspaceID: free.ID, Name: free.Name, Calls: 1, Millicents: 50_000},
		{WorkspaceID: lapsed.ID, Name: lapsed.Name, Calls: 1, Millicents: 10_000},
		{WorkspaceID: specialist.ID, Name: specialist.Name, Plan: "specialist", Calls: 2, Millicents: 6_500, RevenueCents: 598000},
	}
	if !reflect.DeepEqual(e.Businesses, wantBiz) {
		t.Errorf("businesses\n got %+v\nwant %+v", e.Businesses, wantBiz)
	}
	if !e.Businesses[0].Alert() {
		t.Error("$14.00 of AI on a $69 plan should be flagged")
	}
	if e.PublicCalls != 2 || e.PublicMillicents != 600 {
		t.Errorf("public %d calls %d millicents", e.PublicCalls, e.PublicMillicents)
	}
	wantFeatures := []domain.AIFeatureCost{
		{Feature: "aum", Calls: 6, Millicents: 1_460_100, Repeats: 1},
		{Feature: "product_photo", Calls: 2, Millicents: 6_500},
		{Feature: "public", Calls: 2, Millicents: 600, Repeats: 1},
	}
	if !reflect.DeepEqual(e.Features, wantFeatures) {
		t.Errorf("features\n got %+v\nwant %+v", e.Features, wantFeatures)
	}
	wantModels := []domain.AIModelCost{
		{Model: "m-big", Calls: 6, Millicents: 1_460_100},
		{Model: "m-small", Calls: 4, Millicents: 7_100},
	}
	if !reflect.DeepEqual(e.Models, wantModels) {
		t.Errorf("models\n got %+v\nwant %+v", e.Models, wantModels)
	}
	if got := e.MarginAfterAICents(); got != 611800-1468 {
		t.Errorf("margin %d, want %d", got, 611800-1468)
	}
}
