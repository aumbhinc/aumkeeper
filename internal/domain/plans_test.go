package domain

import "testing"

func TestPlanPrices(t *testing.T) {
	std, _ := PlanByKey(PlanStandard)
	spec, _ := PlanByKey(PlanSpecialist)
	if got := std.TotalCents(5); got != 6900 || std.Rate.Interval != BillingMonth {
		t.Errorf("Standard: %d/%s", got, std.Rate.Interval)
	}
	if got := spec.TotalCents(3); got != 150000 || spec.Rate.Interval != BillingWeek {
		t.Errorf("Specialist × 3: %d/%s", got, spec.Rate.Interval)
	}
	if _, ok := PlanByKey("gold"); ok {
		t.Error("unknown plan found")
	}
}
