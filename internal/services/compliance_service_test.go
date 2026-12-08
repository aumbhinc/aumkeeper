package services

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type fakeComplianceRepo struct {
	data         domain.ComplianceData
	today, stale time.Time
	weeks        []time.Time
	tz           string
}

func (f *fakeComplianceRepo) Data(_ context.Context, _ int, today, stale time.Time, weeks []time.Time, tz string) (domain.ComplianceData, error) {
	f.today, f.stale, f.weeks, f.tz = today, stale, weeks, tz
	return f.data, nil
}

func TestComplianceChecks(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	repo := &fakeComplianceRepo{data: domain.ComplianceData{
		MissingSSN:  []string{"A", "B", "C", "D", "E", "F", "G"},
		UnpaidWeeks: []time.Time{time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)},
		LowStock:    []string{"Rice"},
	}}
	svc := NewComplianceService(repo, loc)
	svc.now = func() time.Time { return time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) } // Wed Dec 9 in Chicago

	checks, err := svc.Checks(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !repo.today.Equal(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)) || !repo.stale.Equal(time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)) || repo.tz != "America/Chicago" {
		t.Fatalf("inputs: today=%v stale=%v tz=%q", repo.today, repo.stale, repo.tz)
	}
	if len(repo.weeks) != PayrollCheckWeeks || !repo.weeks[0].Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("weeks: %v", repo.weeks)
	}

	// Failing first, by severity; then passing.
	if checks[0].Key != "ssn" || checks[0].Count != 7 || len(checks[0].Examples) != 5 {
		t.Fatalf("first check: %+v", checks[0])
	}
	if checks[1].Key != "unpaid-weeks" || checks[1].Examples[0] != "Nov 30 – Dec 6" {
		t.Fatalf("second check: %+v", checks[1])
	}
	if checks[2].Key != "low-stock" {
		t.Fatalf("third check: %+v", checks[2])
	}
	for _, c := range checks[3:] {
		if c.Count != 0 {
			t.Fatalf("passing checks should come last: %+v", checks)
		}
	}
	if len(checks) != 8 {
		t.Fatalf("want 8 checks, got %d", len(checks))
	}
}
