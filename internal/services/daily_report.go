package services

import (
	"context"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// DailyReportService builds the owner's daily report (#1100) for the
// business day that is current in the workspace's time zone.
type DailyReportService struct {
	repo *repository.DailyReportRepository
	loc  *time.Location
	now  func() time.Time
}

func NewDailyReportService(repo *repository.DailyReportRepository, loc *time.Location) *DailyReportService {
	if loc == nil {
		loc = time.UTC
	}
	return &DailyReportService{repo: repo, loc: loc, now: time.Now}
}

// WithClock replaces the clock, for tests and rehearsals.
func (s *DailyReportService) WithClock(now func() time.Time) *DailyReportService {
	s.now = now
	return s
}

// Today reads today's report for workspaceID.
func (s *DailyReportService) Today(ctx context.Context, workspaceID int) (domain.DailyReport, error) {
	if workspaceID <= 0 {
		return domain.DailyReport{}, ErrNoWorkspace
	}
	loc := config.BusinessLocation(ctx, s.loc)
	now := s.now()
	today := config.BusinessDate(now, loc)
	return s.repo.Read(ctx, workspaceID, repository.DailyReportScope{
		Today:     today,
		Yesterday: today.AddDate(0, 0, -1),
		Start:     config.BusinessDayStart(today, loc),
		End:       config.BusinessDayStart(today.AddDate(0, 0, 1), loc),
		Now:       now,
	})
}
