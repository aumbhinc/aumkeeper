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
