package domain

import (
	"testing"
	"time"
)

func TestFirstYearFee(t *testing.T) {
	created := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		at   time.Time
		want int
	}{
		{created, SignupFeeCents},
		{created.Add(6 * 24 * time.Hour), SignupFeeCents},
		{created.Add(SignupPriceWindow - time.Second), SignupFeeCents},
		{created.Add(SignupPriceWindow), FirstYearFeeCents},
		{created.Add(40 * 24 * time.Hour), FirstYearFeeCents},
	} {
		if got := FirstYearFee(created, tc.at); got != tc.want {
			t.Errorf("at %v: %d, want %d", tc.at.Sub(created), got, tc.want)
		}
	}
	if SignupFeeCents != 6900 || FirstYearFeeCents != 16900 || TrialLength != 30*24*time.Hour {
		t.Fatal("prices changed: update the site copy and ads too")
	}
}

func TestSpecialistComingSoon(t *testing.T) {
	std, _ := PlanByKey(PlanStandard)
	spec, _ := PlanByKey(PlanSpecialist)
	if !std.Available() || spec.Available() {
		t.Fatal("Standard is available; Specialist is coming soon")
	}
	SpecialistComingSoon = false
	defer func() { SpecialistComingSoon = true }()
	if !spec.Available() {
		t.Fatal("Specialist should be available once launched")
	}
}
