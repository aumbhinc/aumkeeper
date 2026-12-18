package services

import (
	"context"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// AdminBusinessLimit is how many businesses the admin overview lists.
const AdminBusinessLimit = 500

// AdminService builds AumKeeper's own overview of every business. Callers
// check that the user is AumKeeper staff first (BillingService.IsAdmin).
type AdminService struct {
	repo repository.AdminRepository
	loc  *time.Location
	now  func() time.Time
}

func NewAdminService(repo repository.AdminRepository, loc *time.Location) *AdminService {
	if loc == nil {
		loc = time.UTC
	}
	return &AdminService{repo: repo, loc: loc, now: time.Now}
}

// Overview returns today's numbers. The funnel, the stuck list and the
// sign-up chart cover the last domain.FunnelDays days, today included.
func (s *AdminService) Overview(ctx context.Context) (domain.AdminOverview, error) {
	now := s.now().In(s.loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc)
	first := today.AddDate(0, 0, -(domain.FunnelDays - 1))
	o, err := s.repo.Overview(ctx, now, first, s.loc.String(), AdminBusinessLimit)
	if err != nil {
		return o, err
	}
	o.SignupsByDay = fillDays(o.SignupsByDay, first, domain.FunnelDays, s.loc)

	firstWeek := weekStart(today).AddDate(0, 0, -7*(domain.ActivationWeeks-1))
	cohorts, err := s.repo.Activation(ctx, firstWeek, s.loc.String())
	if err != nil {
		return o, err
	}
	o.Activation = fillWeeks(cohorts, firstWeek, domain.ActivationWeeks, s.loc)
	return o, nil
}

// weekStart is the Monday on or before day.
func weekStart(day time.Time) time.Time {
	back := (int(day.Weekday()) + 6) % 7 // Monday 0 … Sunday 6
	return time.Date(day.Year(), day.Month(), day.Day()-back, 0, 0, 0, 0, day.Location())
}

// fillWeeks returns n weekly cohorts from first, using got's counts and
// empty cohorts for weeks missing from it. got's weeks are dates.
func fillWeeks(got []domain.ActivationCohort, first time.Time, n int, loc *time.Location) []domain.ActivationCohort {
	byWeek := map[string]domain.ActivationCohort{}
	for _, c := range got {
		byWeek[c.WeekStart.Format("2006-01-02")] = c
	}
	out := make([]domain.ActivationCohort, n)
	for i := range out {
		wk := time.Date(first.Year(), first.Month(), first.Day()+7*i, 0, 0, 0, 0, loc)
		c := byWeek[wk.Format("2006-01-02")]
		c.WeekStart = wk
		out[i] = c
	}
	return out
}

// fillDays returns n days from first with the counts in got and zero for
// days missing from it. got's days are dates (any time zone).
func fillDays(got []domain.DayCount, first time.Time, n int, loc *time.Location) []domain.DayCount {
	counts := map[string]int{}
	for _, d := range got {
		counts[d.Day.Format("2006-01-02")] += d.Count
	}
	out := make([]domain.DayCount, n)
	for i := range out {
		day := time.Date(first.Year(), first.Month(), first.Day()+i, 0, 0, 0, 0, loc)
		out[i] = domain.DayCount{Day: day, Count: counts[day.Format("2006-01-02")]}
	}
	return out
}

// AIEconomics reports this UTC month's AI spending per business, workflow
// and model against plan revenue (#1093).
func (s *AdminService) AIEconomics(ctx context.Context) (domain.AIEconomics, error) {
	return s.repo.AIEconomics(ctx, s.now())
}
