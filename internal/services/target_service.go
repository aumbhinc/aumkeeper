package services

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	moneyfmt "aumkeeper/internal/money"
	"aumkeeper/internal/repository"
)

// TargetReasonMax is the longest reason for revising a target.
const TargetReasonMax = 500

// TargetForm is what the target form posts, as text.
type TargetForm struct {
	Measure, Baseline, Target, Budget, From, To, Owner string
}

// TargetService sets targets and measures them against the reports.
type TargetService struct {
	repo    repository.TargetRepository
	reports *ReportService
	team    repository.TeamRepository // names the people who can own a target; may be nil
}

func NewTargetService(repo repository.TargetRepository, reports *ReportService, team repository.TeamRepository) *TargetService {
	return &TargetService{repo: repo, reports: reports, team: team}
}

// Today is the business date, for the form's default dates.
func (s *TargetService) Today(ctx context.Context) time.Time { return s.reports.Today(ctx) }

// Owners are the people in the workspace who can own a target: not an
// accountant, who can't open targets.
func (s *TargetService) Owners(ctx context.Context, workspaceID int) ([]domain.Member, error) {
	if s.team == nil {
		return nil, nil
	}
	members, err := s.team.Members(ctx, workspaceID)
	return slices.DeleteFunc(members, func(m domain.Member) bool { return m.Role == domain.RoleAccountant }), err
}

// optionalCents reads an amount that may be left blank.
func optionalCents(s string) (*int64, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	c, err := moneyfmt.Parse(s)
	if err != nil {
		return nil, ErrInvalidInput
	}
	v := int64(c)
	return &v, nil
}

// Save makes or updates the draft target for a measure and period. The
// owner defaults to the person saving.
func (s *TargetService) Save(ctx context.Context, workspaceID, userID int, f TargetForm) (domain.Target, error) {
	if domain.TargetMeasureLabel(f.Measure) == "" {
		return domain.Target{}, ErrInvalidInput
	}
	target, err := moneyfmt.Parse(f.Target)
	if err != nil || target <= 0 {
		return domain.Target{}, ErrInvalidInput
	}
	baseline, err := optionalCents(f.Baseline)
	if err != nil {
		return domain.Target{}, err
	}
	budget, err := optionalCents(f.Budget)
	if err != nil {
		return domain.Target{}, err
	}
	from, err1 := time.Parse(time.DateOnly, f.From)
	to, err2 := time.Parse(time.DateOnly, f.To)
	if err1 != nil || err2 != nil {
		return domain.Target{}, ErrInvalidInput
	}
	if to.Before(from) || to.Sub(from) > (MaxReportDays-1)*24*time.Hour {
		return domain.Target{}, ErrReportRange
	}
	owner := userID
	if strings.TrimSpace(f.Owner) != "" {
		if owner, err = strconv.Atoi(strings.TrimSpace(f.Owner)); err != nil || owner <= 0 {
			return domain.Target{}, ErrInvalidInput
		}
	}
	return s.repo.Save(ctx, workspaceID, userID, repository.TargetInput{
		Measure: f.Measure, BaselineCents: baseline, TargetCents: int64(target), BudgetCents: budget,
		PeriodStart: from, PeriodEnd: to, OwnerUserID: owner,
	})
}

// Approve approves a draft target.
func (s *TargetService) Approve(ctx context.Context, workspaceID, userID, id int) error {
	return s.repo.Approve(ctx, workspaceID, userID, id)
}

// Revise changes an approved target on purpose, with a reason that is kept.
func (s *TargetService) Revise(ctx context.Context, workspaceID, userID, id int, target, budget, reason string) error {
	t, err := moneyfmt.Parse(target)
	if err != nil || t <= 0 {
		return ErrInvalidInput
	}
	b, err := optionalCents(budget)
	if err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > TargetReasonMax {
		return ErrInvalidInput
	}
	return s.repo.Revise(ctx, workspaceID, userID, id, int64(t), b, reason)
}

// Progress lists the workspace's targets, each against the figure the
// executive report gives for the same period.
func (s *TargetService) Progress(ctx context.Context, workspaceID int) ([]domain.TargetProgress, error) {
	targets, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	today := s.reports.Today(ctx)
	type span struct{ from, to time.Time }
	reports := map[span]domain.ExecutiveSummary{}
	var out []domain.TargetProgress
	for _, t := range targets {
		k := span{t.PeriodStart, t.PeriodEnd}
		rep, ok := reports[k]
		if !ok {
			// Only a period that has begun has anything to read.
			if !today.Before(t.PeriodStart) {
				if rep, err = s.reports.Executive(ctx, workspaceID, t.PeriodStart, t.PeriodEnd); err != nil {
					return nil, err
				}
			}
			reports[k] = rep
		}
		out = append(out, MeasureTarget(t, rep, today))
	}
	return out, nil
}

// ActualFor reads a measure from an executive summary. Known is false when
// nothing was recorded in the period, so "no data yet" is not shown as $0.
func ActualFor(measure string, r domain.ExecutiveSummary) domain.TargetActual {
	switch measure {
	case domain.TargetSales:
		return domain.TargetActual{Cents: int64(math.Round(r.Sales * 100)), Known: r.Orders != 0 || r.Sales != 0}
	case domain.TargetCollected:
		return domain.TargetActual{Cents: int64(math.Round(r.Collected * 100)), Known: r.Orders != 0 || r.Collected != 0 || r.Invoiced != 0}
	}
	return domain.TargetActual{}
}

// MeasureTarget puts a target against a report for its period. today is
// the business date. Attainment is the actual over the target, rounded to a
// whole percent; the gap is target less actual, negative once passed.
func MeasureTarget(t domain.Target, r domain.ExecutiveSummary, today time.Time) domain.TargetProgress {
	p := domain.TargetProgress{Target: t, State: "upcoming"}
	if today.Before(t.PeriodStart) {
		return p
	}
	p.Actual = ActualFor(t.Measure, r)
	if !p.Actual.Known {
		p.State = "nodata"
		return p
	}
	p.GapCents = t.TargetCents - p.Actual.Cents
	p.Percent = int(math.Round(float64(p.Actual.Cents) * 100 / float64(t.TargetCents)))
	switch {
	case p.Actual.Cents >= t.TargetCents:
		p.State = "reached"
	case today.After(t.PeriodEnd):
		p.State = "missed"
	default:
		p.State = "inprogress"
		p.PaceCents = paceCents(t, today)
		p.AheadOfPace = p.Actual.Cents >= p.PaceCents
	}
	return p
}

// paceCents is the share of the target that even progress would reach by
// the end of today: target × days elapsed (today included) ÷ days in the
// period. Dates are whole business days, so the time of day never matters.
func paceCents(t domain.Target, today time.Time) int64 {
	day := func(d time.Time) int64 {
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
	}
	total := day(t.PeriodEnd) - day(t.PeriodStart) + 1
	if total <= 0 {
		return t.TargetCents
	}
	elapsed := min(max(day(today)-day(t.PeriodStart)+1, 0), total)
	return int64(math.Round(float64(t.TargetCents) * float64(elapsed) / float64(total)))
}
