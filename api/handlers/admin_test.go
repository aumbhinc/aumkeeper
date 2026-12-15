package handlers

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestAdminView(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, la)
	days := make([]domain.DayCount, domain.FunnelDays)
	for i := range days {
		days[i] = domain.DayCount{Day: now.AddDate(0, 0, i-domain.FunnelDays+1), Count: 1}
	}
	days[len(days)-1].Count = 4
	paidThrough := time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC)
	o := domain.AdminOverview{
		Businesses: 4, Trialing: 2, PayingCard: 1, PayingInPerson: 1, MonthlyCents: 6900 + 400000, OpenOrders: 1,
		Funnel:       domain.AdminFunnel{Requested: 10, Verified: 8, SetUp: 4},
		SignupsByDay: days,
		Recent: []domain.AdminBusiness{
			{Name: "Late", Sub: domain.Subscription{Status: "trialing", TrialEndsAt: now.Add(10 * 24 * time.Hour)}, CreatedAt: now},
			{Name: "Soon", Sub: domain.Subscription{Status: "trialing", TrialEndsAt: now.Add(2 * 24 * time.Hour)}, CreatedAt: now.Add(-24 * time.Hour), Products: 3},
			{Name: "Shop", Sub: domain.Subscription{Status: "active", Plan: "specialist", Locations: 2, PaymentMethod: "in_person", PaidThrough: &paidThrough}, CreatedAt: now.AddDate(-1, 0, 0), Staff: 3, Orders: 1},
			{Name: "Card", Sub: domain.Subscription{Status: "active", Plan: "standard", PaymentMethod: "card"}, CreatedAt: now},
		},
		Stuck: []domain.AdminStuckUser{{Email: "a@x.com", CreatedAt: now, Verified: true}, {Email: "b@x.com", CreatedAt: now}},
	}
	v := adminView(o, now, la)

	if v.Tiles[0].Value != "10" || v.ChartTotal != 33 || v.ChartMax != 4 || !v.Chart[len(v.Chart)-1].Today || v.Chart[0].Pct != 25 {
		t.Errorf("chart: week %s total %d max %d", v.Tiles[0].Value, v.ChartTotal, v.ChartMax)
	}
	if v.Tiles[3].Value != "$4,069.00" || !v.Tiles[4].Alert || v.Tiles[4].Href != "/admin/billing" {
		t.Errorf("tiles %+v", v.Tiles)
	}
	if v.Funnel[1].Pct != 80 || v.Funnel[2].Pct != 40 {
		t.Errorf("funnel %+v", v.Funnel)
	}
	if len(v.TrialsEnding) != 1 || v.TrialsEnding[0].Name != "Soon" || v.TrialsEnding[0].Plan != "Trial · 2 days left" {
		t.Errorf("trials ending %+v", v.TrialsEnding)
	}
	shop := v.Businesses[2]
	if shop.Plan != "Specialist × 2 · in person · paid through Jan 7" || shop.Stage != "paying" || shop.Idle {
		t.Errorf("shop %+v", shop)
	}
	if !strings.HasPrefix(shop.Usage, "3 staff · 0 products") || shop.SignedUp != "Dec 8, 2025" {
		t.Errorf("shop usage %q signed up %q", shop.Usage, shop.SignedUp)
	}
	if v.Businesses[3].Plan != "Intelligent · card" || !v.Businesses[0].Idle || v.Businesses[1].SignedUp != "Yesterday" {
		t.Errorf("rows %+v", v.Businesses)
	}
	if len(v.Filters) != 3 || v.Filters[1].Key != "trial" || v.Filters[1].Count != 2 {
		t.Errorf("filters %+v", v.Filters)
	}
	if v.StuckEmails != "a@x.com, b@x.com" || !v.Stuck[0].Clicked || v.Stuck[1].Step != "Never clicked the sign-in link" {
		t.Errorf("stuck %+v", v.Stuck)
	}
}

// The activation table lists weeks newest first with a total row, marks
// steps most of a cohort hasn't reached, and each business shows its
// next step.
func TestAdminViewActivation(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, la)
	reached := func(n ...int) (r [domain.ActivationStepCount]int) {
		copy(r[:], n)
		return
	}
	o := domain.AdminOverview{
		SignupsByDay: []domain.DayCount{{Day: now, Count: 1}},
		Activation: []domain.ActivationCohort{
			{WeekStart: time.Date(2026, 11, 30, 0, 0, 0, 0, la), SignedUp: 4, Reached: reached(4, 3, 1, 2, 2, 1)},
			{WeekStart: time.Date(2026, 12, 7, 0, 0, 0, 0, la), SignedUp: 0},
		},
		Recent: []domain.AdminBusiness{
			{Name: "New", CreatedAt: now, Sub: domain.Subscription{Status: "trialing", TrialEndsAt: now.AddDate(0, 0, 14)},
				Activation: domain.Activation{true, false, false, true}},
			{Name: "Done", CreatedAt: now, Sub: domain.Subscription{Status: "active", Plan: "standard"},
				Activation: domain.Activation{true, true, true, true, true, true}},
		},
	}
	v := adminView(o, now, la)

	if len(v.ActivationSteps) != domain.ActivationStepCount || v.ActivationSteps[domain.StepPaid] != "Paid" {
		t.Errorf("steps %v", v.ActivationSteps)
	}
	if len(v.Activation) != 2 || v.Activation[0].Week != "Dec 7" || v.Activation[1].Week != "Nov 30" {
		t.Fatalf("weeks %+v", v.Activation)
	}
	nov := v.Activation[1]
	if nov.Steps[domain.StepStaff].Pct != 100 || nov.Steps[domain.StepRated].Pct != 25 || !nov.Steps[domain.StepRated].Low || nov.Steps[domain.StepProduct].Low {
		t.Errorf("nov cells %+v", nov.Steps)
	}
	if v.ActivationTotal.SignedUp != 4 || v.ActivationTotal.Steps[domain.StepTask].Count != 3 {
		t.Errorf("total %+v", v.ActivationTotal)
	}
	if v.Businesses[0].Progress != "2 of 6 steps" || v.Businesses[0].NextStep != "Assign a task" {
		t.Errorf("new business %+v", v.Businesses[0])
	}
	if v.Businesses[1].Progress != "6 of 6 steps" || v.Businesses[1].NextStep != "" {
		t.Errorf("done business %+v", v.Businesses[1])
	}
}

// Paid retention lists months newest first, keeps at most RetentionMonths
// rows but totals every month, and an overdue plan shows its revenue at
// risk.
func TestAdminViewRetention(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var cohorts []domain.PaidCohort
	for i := range RetentionMonths + 2 {
		cohorts = append(cohorts, domain.PaidCohort{Month: time.Date(2025, time.Month(i+1), 1, 0, 0, 0, 0, time.UTC), Started: 2, Active: 1, Ended: 1})
	}
	cohorts[len(cohorts)-1] = domain.PaidCohort{Month: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), Started: 4, Active: 3, PastDue: 1}
	o := domain.AdminOverview{PastDue: 1, AtRiskCents: 433333, PaidLocations: 3, PaidCohorts: cohorts}
	v := adminView(o, now, time.UTC)

	if len(v.Retention) != RetentionMonths || v.Retention[0].Month != "Feb 2026" || v.Retention[0].Pct != 75 || v.Retention[0].PastDue != 1 {
		t.Errorf("retention %+v", v.Retention)
	}
	if tot := v.RetentionTotal; tot.Started != 30 || tot.Active != 16 || tot.PastDue != 1 || tot.Ended != 13 || tot.Pct != 53 {
		t.Errorf("total %+v", v.RetentionTotal)
	}
	overdue := v.Tiles[len(v.Tiles)-1]
	if overdue.Label != "Payment overdue" || overdue.Note != "$4,333.33 MRR at risk" || !overdue.Alert {
		t.Errorf("overdue tile %+v", overdue)
	}
	if !strings.HasSuffix(v.Tiles[2].Note, "3 locations") {
		t.Errorf("paying note %q", v.Tiles[2].Note)
	}
}
