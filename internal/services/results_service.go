package services

import (
	"context"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// ResultDays is the length of each side of the comparison: four weeks, so
// that both hold the same weekdays.
const ResultDays = 28

// ResultsService compares a business with itself, before its routines
// started and since (#1428). It reads; it keeps nothing.
type ResultsService struct {
	routines *repository.RoutineRepository
	reports  *ReportService
	loc      *time.Location
	now      func() time.Time
}

func NewResultsService(r *repository.RoutineRepository, reports *ReportService, loc *time.Location) *ResultsService {
	if loc == nil {
		loc = time.UTC
	}
	return &ResultsService{routines: r, reports: reports, loc: loc, now: time.Now}
}

// WithClock sets the clock, for tests.
func (s *ResultsService) WithClock(now func() time.Time) *ResultsService {
	s.now = now
	return s
}

// Results is the comparison. After is nil until a full week has passed.
type Results struct {
	Started time.Time // business date the first routine was turned on; zero: not yet
	Before  domain.ResultPeriod
	After   *domain.ResultPeriod
	// BooksBefore is the last calendar month that ended before the start (or
	// before today). BooksAfter is the latest one that began after it.
	BooksBefore domain.BooksMonth
	BooksAfter  *domain.BooksMonth
	// Ready is the day After can first be shown.
	Ready time.Time
}

// Compare reads both periods. Before is the four weeks up to the day
// before the start, or up to yesterday while nothing runs. After is the
// latest whole weeks since the day after the start, four at most.
func (s *ResultsService) Compare(ctx context.Context, acct domain.Account) (Results, error) {
	var out Results
	if err := manager(acct); err != nil {
		return out, err
	}
	loc := config.BusinessLocation(ctx, s.loc)
	today := config.BusinessDate(s.now(), loc)
	at, err := s.routines.RoutinesStarted(ctx, acct.Workspace.ID)
	if err != nil {
		return out, err
	}
	last := today.AddDate(0, 0, -1)
	if !at.IsZero() {
		out.Started = config.BusinessDate(at, loc)
		last = out.Started.AddDate(0, 0, -1)
		out.Ready = out.Started.AddDate(0, 0, 8)
	}
	if out.BooksBefore, err = s.routines.BooksMonth(ctx, acct.Workspace.ID, monthStart(last.AddDate(0, 0, 1)).AddDate(0, -1, 0)); err != nil {
		return out, err
	}
	if m := monthStart(today).AddDate(0, -1, 0); !at.IsZero() && m.After(out.Started) {
		books, err := s.routines.BooksMonth(ctx, acct.Workspace.ID, m)
		if err != nil {
			return out, err
		}
		out.BooksAfter = &books
	}
	if out.Before, err = s.period(ctx, acct.Workspace.ID, last.AddDate(0, 0, 1-ResultDays), last, loc); err != nil || at.IsZero() {
		return out, err
	}
	// The day it started is in neither: part of it was before.
	full := int(today.Sub(out.Started).Hours()/24) - 1
	days := min(full/7*7, ResultDays)
	if days < 7 {
		return out, nil
	}
	end := today.AddDate(0, 0, -1)
	after, err := s.period(ctx, acct.Workspace.ID, end.AddDate(0, 0, 1-days), end, loc)
	if err != nil {
		return out, err
	}
	out.After = &after
	return out, nil
}

// monthStart is the first day of the month that holds day.
func monthStart(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func (s *ResultsService) period(ctx context.Context, ws int, from, to time.Time, loc *time.Location) (domain.ResultPeriod, error) {
	p := domain.ResultPeriod{From: from, To: to, Days: int(to.Sub(from).Hours()/24) + 1}
	sum, err := s.reports.Executive(ctx, ws, from, to)
	if err != nil {
		return p, err
	}
	p.Sales, p.GrossProfit, p.GrossProfitKnown, p.StaffHours = sum.Sales, sum.GrossProfit, sum.GrossProfitKnown, sum.StaffHours
	for _, d := range sum.DailySales {
		if d.Amount != 0 {
			p.SalesDays++
		}
	}
	waste, err := s.reports.Waste(ctx, ws, from, to)
	if err != nil {
		return p, err
	}
	p.WasteCents, p.WasteLines, p.WasteUnknown = waste.CostCents, len(waste.Lines), waste.UnknownLines
	p.PeriodRecords, err = s.routines.PeriodRecords(ctx, ws, config.BusinessDayStart(from, loc), config.BusinessDayStart(to.AddDate(0, 0, 1), loc), loc.String())
	return p, err
}
