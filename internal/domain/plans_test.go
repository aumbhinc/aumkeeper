package domain

import "testing"

func TestPlanPrices(t *testing.T) {
	std, _ := PlanByKey(PlanStandard)
	spec, _ := PlanByKey(PlanSpecialist)
	if got := std.MonthlyTotalCents(5); got != 6900 {
		t.Errorf("Standard is not per location: %d", got)
	}
	if got := spec.MonthlyTotalCents(3); got != 600000 {
		t.Errorf("Specialist × 3: %d", got)
	}
	if _, ok := PlanByKey("gold"); ok {
		t.Error("unknown plan found")
	}
}
