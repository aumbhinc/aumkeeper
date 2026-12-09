package services

import (
	"aumkeeper/internal/config"
	"context"
	"errors"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// MaxReportDays is the longest date range a report covers.
const MaxReportDays = 366

// ErrReportRange is returned for a date range that is backwards or too long.
var ErrReportRange = errors.New("choose a start date on or before the end date, at most a year apart")

type ReportService struct {
	repo repository.ReportRepository
	loc  *time.Location
	now  func() time.Time
}

func NewReportService(repo repository.ReportRepository, loc *time.Location) *ReportService {
	if loc == nil {
		loc = time.UTC
	}
	return &ReportService{repo: repo, loc: loc, now: time.Now}
}

// Today is the current date in the service's time zone (midnight UTC).
func (s *ReportService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// MonthToDate is the default range: the 1st of this month through today.
func (s *ReportService) MonthToDate(ctx context.Context) (from, to time.Time) {
	today := s.Today(ctx)
	return today.AddDate(0, 0, 1-today.Day()), today
}

// Executive returns the executive summary for [from, to] (inclusive dates).
func (s *ReportService) Executive(ctx context.Context, workspaceID int, from, to time.Time) (domain.ExecutiveSummary, error) {
	if workspaceID <= 0 {
		return domain.ExecutiveSummary{}, ErrNoWorkspace
	}
	if to.Before(from) || to.Sub(from) > (MaxReportDays-1)*24*time.Hour {
		return domain.ExecutiveSummary{}, ErrReportRange
	}
	// Staff hours: from midnight on `from` to midnight after `to`, local.
	loc := config.BusinessLocation(ctx, s.loc)
	start := config.BusinessDayStart(from, loc)
	end := config.BusinessDayStart(to.AddDate(0, 0, 1), loc)
	return s.repo.Executive(ctx, workspaceID, from, to, s.Today(ctx), start, end)
}
