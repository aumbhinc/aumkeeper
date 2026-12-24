package services

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Someone set to Inactive partway through a period is still calculated at the
// full period's salary, so the run must say so before the owner pays it.
func TestPayRunFlagsFullSalaryForInactivePerson(t *testing.T) {
	svc, repo, entries, loc := payrollFixture(t)
	for i := range repo.staff {
		if repo.staff[i].Name == "Dan" {
			repo.staff[i].Status = "inactive"
		}
	}
	out := time.Date(2026, 12, 7, 11, 0, 0, 0, loc)
	shift := entries.all[0]
	shift.ID, shift.StaffID, shift.StaffName = 100, 4, "Dan"
	shift.ClockIn, shift.ClockOut = out.Add(-2*time.Hour), &out
	entries.all = append(entries.all, shift)

	p, err := svc.Preview(context.Background(), 1, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), 1)
	if err != nil {
		t.Fatal(err)
	}
	dan := lineFor(t, p.Run, "Dan")
	if dan.Gross != 1000 {
		t.Fatalf("Dan's gross = %v, the amount is not changed by this warning", dan.Gross)
	}
	if !strings.Contains(dan.Note, "full period") {
		t.Errorf("note = %q, want a full-period warning", dan.Note)
	}
	if note := lineFor(t, p.Run, "Cara").Note; note != "" {
		t.Errorf("an active salaried person was flagged: %q", note)
	}
}
