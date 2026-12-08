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
	return o, nil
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
