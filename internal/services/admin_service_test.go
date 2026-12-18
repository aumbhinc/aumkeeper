package services

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type fakeAdminRepo struct {
	now, since time.Time
	tz         string
	limit      int
	out        domain.AdminOverview

	activationSince time.Time
	cohorts         []domain.ActivationCohort
}

func (f *fakeAdminRepo) Activation(_ context.Context, since time.Time, _ string) ([]domain.ActivationCohort, error) {
	f.activationSince = since
	return f.cohorts, nil
}

func (f *fakeAdminRepo) Overview(_ context.Context, now, since time.Time, tz string, limit int) (domain.AdminOverview, error) {
	f.now, f.since, f.tz, f.limit = now, since, tz, limit
	return f.out, nil
}

func TestAdminOverviewFillsDays(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	repo := &fakeAdminRepo{out: domain.AdminOverview{SignupsByDay: []domain.DayCount{
		{Day: day(11, 9), Count: 2}, {Day: day(12, 8), Count: 5},
	}}}
	svc := NewAdminService(repo, la)
	svc.now = func() time.Time { return time.Date(2026, 12, 8, 20, 0, 0, 0, la) }

	o, err := svc.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if repo.tz != "America/Los_Angeles" || repo.limit != AdminBusinessLimit {
		t.Errorf("tz %q limit %d", repo.tz, repo.limit)
	}
	if want := time.Date(2026, 11, 9, 0, 0, 0, 0, la); !repo.since.Equal(want) {
		t.Errorf("since %v, want %v", repo.since, want)
	}
	if len(o.SignupsByDay) != domain.FunnelDays {
		t.Fatalf("%d days, want %d", len(o.SignupsByDay), domain.FunnelDays)
	}
	first, last := o.SignupsByDay[0], o.SignupsByDay[domain.FunnelDays-1]
	if first.Day.Format("Jan 2") != "Nov 9" || first.Count != 2 {
		t.Errorf("first day %s = %d", first.Day.Format("Jan 2"), first.Count)
	}
	if last.Day.Format("Jan 2") != "Dec 8" || last.Count != 5 {
		t.Errorf("last day %s = %d", last.Day.Format("Jan 2"), last.Count)
	}
	total := 0
	for _, d := range o.SignupsByDay {
		total += d.Count
	}
	if total != 7 {
		t.Errorf("total %d, want 7", total)
	}
}

func TestAdminBusinessStage(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	for status, want := range map[string]string{"active": "paying", "past_due": "past_due", "canceled": "canceled"} {
		if got := (domain.AdminBusiness{Sub: domain.Subscription{Status: status}}).Stage(now); got != want {
			t.Errorf("%s: %s, want %s", status, got, want)
		}
	}
	trial := domain.AdminBusiness{Sub: domain.Subscription{Status: "trialing", TrialEndsAt: now.Add(time.Hour)}}
	if trial.Stage(now) != "trial" || trial.Stage(now.Add(2*time.Hour)) != "trial_ended" {
		t.Error("trial stages wrong")
	}
}

// The activation table always shows the last ActivationWeeks weeks, each
// starting Monday, with empty weeks filled in.
func TestAdminOverviewFillsActivationWeeks(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	repo := &fakeAdminRepo{cohorts: []domain.ActivationCohort{
		{WeekStart: time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC), SignedUp: 4, Reached: [domain.ActivationStepCount]int{3, 2, 1, 2, 1, 1}},
		{WeekStart: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), SignedUp: 2},
	}}
	svc := NewAdminService(repo, la)
	// Tuesday Dec 8, 2026, late evening: still Tuesday in Los Angeles.
	svc.now = func() time.Time { return time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC) }

	o, err := svc.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 19, 0, 0, 0, 0, la); !repo.activationSince.Equal(want) {
		t.Errorf("since %v, want Monday %v", repo.activationSince, want)
	}
	if len(o.Activation) != domain.ActivationWeeks {
		t.Fatalf("%d weeks, want %d", len(o.Activation), domain.ActivationWeeks)
	}
	first, last := o.Activation[0], o.Activation[domain.ActivationWeeks-1]
	if first.WeekStart.Format("Mon Jan 2") != "Mon Oct 19" || first.SignedUp != 4 || first.Reached[domain.StepPaid] != 1 {
		t.Errorf("first week %+v", first)
	}
	if last.WeekStart.Format("Mon Jan 2") != "Mon Dec 7" || last.SignedUp != 2 {
		t.Errorf("last week %+v", last)
	}
	if o.Activation[3].SignedUp != 0 || o.Activation[3].WeekStart.Weekday() != time.Monday {
		t.Errorf("empty week %+v", o.Activation[3])
	}
}

func TestActivationNext(t *testing.T) {
	var a domain.Activation
	if i, ok := a.Next(); !ok || i != domain.StepStaff || a.Done() != 0 {
		t.Errorf("new business: next %d %v", i, ok)
	}
	a[domain.StepStaff], a[domain.StepProduct] = true, true
	if i, _ := a.Next(); i != domain.StepTask || a.Done() != 2 {
		t.Errorf("next %d done %d", i, a.Done())
	}
	for i := range a {
		a[i] = true
	}
	if _, ok := a.Next(); ok {
		t.Error("all done should have no next step")
	}
}

func (f *fakeAdminRepo) Users(context.Context, time.Time, string, int, int) ([]domain.AdminUser, error) {
	return nil, nil
}

func (f *fakeAdminRepo) AIEconomics(context.Context, time.Time) (domain.AIEconomics, error) {
	return domain.AIEconomics{}, nil
}
