package services

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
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

// TaxOnBooks returns the tax on sales and purchases in the books for
// [from, to] (inclusive dates, #1538). Read-only.
func (s *ReportService) TaxOnBooks(ctx context.Context, workspaceID int, from, to time.Time) (accounting.TaxOnBooks, error) {
	if workspaceID <= 0 {
		return accounting.TaxOnBooks{}, ErrNoWorkspace
	}
	if to.Before(from) || to.Sub(from) > (MaxReportDays-1)*24*time.Hour {
		return accounting.TaxOnBooks{}, ErrReportRange
	}
	return s.repo.TaxOnBooks(ctx, workspaceID, from, to)
}

// Waste returns the stock taken out as damaged, expired or lost in
// [from, to] (inclusive dates, the business's own days), by product and at
// the cost when it was taken out (#1117). Read-only.
func (s *ReportService) Waste(ctx context.Context, workspaceID int, from, to time.Time) (domain.WasteReport, error) {
	if workspaceID <= 0 {
		return domain.WasteReport{}, ErrNoWorkspace
	}
	if to.Before(from) || to.Sub(from) > (MaxReportDays-1)*24*time.Hour {
		return domain.WasteReport{}, ErrReportRange
	}
	loc := config.BusinessLocation(ctx, s.loc)
	return s.repo.Waste(ctx, workspaceID, config.BusinessDayStart(from, loc), config.BusinessDayStart(to.AddDate(0, 0, 1), loc))
}

// ProductReport returns every product sold in [from, to] (inclusive dates),
// sorted by order (a domain.ProductSort value; anything else means sales),
// largest first. Read-only (#1653).
func (s *ReportService) ProductReport(ctx context.Context, workspaceID int, from, to time.Time, channel, order string) (domain.ProductReport, error) {
	if workspaceID <= 0 {
		return domain.ProductReport{}, ErrNoWorkspace
	}
	if to.Before(from) || to.Sub(from) > (MaxReportDays-1)*24*time.Hour {
		return domain.ProductReport{}, ErrReportRange
	}
	report, err := s.repo.ProductReport(ctx, workspaceID, from, to, channel)
	if err != nil {
		return domain.ProductReport{}, err
	}
	report.Sort(order)
	return report, nil
}
