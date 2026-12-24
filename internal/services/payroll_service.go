package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// OvertimeMultiplier is the pay rate for overtime hours.
const OvertimeMultiplier = 1.5

var (
	// ErrPayPeriod: a pay run must start on a Monday and cover 1 or 2 weeks.
	ErrPayPeriod = errors.New("a pay run starts on a Monday and covers 1 or 2 weeks")
	// ErrPayPeriodOpen: the period has not ended yet.
	ErrPayPeriodOpen = errors.New("this pay period has not ended yet")
	// ErrOpenShifts: someone is still clocked in during the period.
	ErrOpenShifts = errors.New("clock out every open shift in this period before saving the pay run")
	// ErrPayRunExists: a run for this period already exists.
	ErrPayRunExists = errors.New("a pay run for this period already exists")
	// ErrUnpaidHours: someone has hours in the run but no pay (no wage set
	// or an unknown pay frequency), so paying it would leave their hours unpaid.
	ErrUnpaidHours = errors.New("someone has hours but no pay: set their wage and pay frequency first")
	// ErrPayRunOverlap: the period overlaps a run that starts on another date.
	ErrPayRunOverlap = errors.New("this pay period overlaps an existing pay run")
	// ErrPayRunPaid: paid runs cannot change.
	ErrPayRunPaid = errors.New("this pay run is already paid")
	// ErrPayHoursChanged: a shift in the period changed while the run was
	// being saved (#541).
	ErrPayHoursChanged = errors.New("hours changed, review the pay run again")
)

type PayrollService struct {
	repo    repository.PayrollRepository
	entries repository.TimeEntryRepository
	loc     *time.Location
	now     func() time.Time
}

func NewPayrollService(repo repository.PayrollRepository, entries repository.TimeEntryRepository, loc *time.Location) *PayrollService {
	if loc == nil {
		loc = time.UTC
	}
	return &PayrollService{repo: repo, entries: entries, loc: loc, now: time.Now}
}

// Today is the current date in the service's time zone (midnight UTC).
func (s *PayrollService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// LastFullWeek is the Monday starting the most recent week that has ended.
func (s *PayrollService) LastFullWeek(ctx context.Context) time.Time {
	today := s.Today(ctx)
	offset := (int(today.Weekday()) + 6) % 7 // days since Monday
	return today.AddDate(0, 0, -offset-7)
}

// PayPreview is a computed pay run with anything that needs attention.
type PayPreview struct {
	Run        domain.PayrollRun
	OpenShifts []string // names of staff still clocked in during the period
	// Unreviewed counts finished shifts in the period a manager has not
	// reviewed yet (#428). A shift that crosses into the next week counts once.
	Unreviewed int
	Ended      bool // the period is over
}

// Preview computes gross pay for `weeks` weeks starting Monday `start`
// (a date-only value).
func (s *PayrollService) Preview(ctx context.Context, workspaceID int, start time.Time, weeks int) (PayPreview, error) {
	if workspaceID <= 0 {
		return PayPreview{}, ErrNoWorkspace
	}
	if start.Weekday() != time.Monday || weeks < 1 || weeks > 2 {
		return PayPreview{}, ErrPayPeriod
	}
	end := start.AddDate(0, 0, 7*weeks-1)
	p := PayPreview{
		Run:   domain.PayrollRun{WorkspaceID: workspaceID, PeriodStart: start, PeriodEnd: end, Status: domain.PayrollDraft},
		Ended: s.Today(ctx).After(end),
	}

	staff, err := s.repo.StaffPay(ctx, workspaceID)
	if err != nil {
		return PayPreview{}, err
	}

	// Hours per staff member, week by week (overtime is weekly).
	hours := map[int]*payTally{}
	names := map[int]string{}
	open := map[string]bool{}
	counted := map[int]bool{}
	for w := 0; w < weeks; w++ {
		day := start.AddDate(0, 0, 7*w)
		loc := config.BusinessLocation(ctx, s.loc)
		wkStart := config.BusinessDayStart(day, loc)
		wkEnd := config.BusinessDayStart(day.AddDate(0, 0, 7), loc)
		entries, err := s.entries.Overlapping(ctx, workspaceID, wkStart, wkEnd)
		if err != nil {
			return PayPreview{}, err
		}
		for _, e := range entries {
			if !counted[e.ID] && !e.Open() && !e.Reviewed {
				p.Unreviewed++
			}
			counted[e.ID] = true
		}
		for _, row := range buildTimesheet(entries, wkStart, loc, s.now()).Rows {
			t := hours[row.StaffID]
			if t == nil {
				t = &payTally{}
				hours[row.StaffID] = t
			}
			t.regular += row.Total - row.Overtime
			t.overtime += row.Overtime
			names[row.StaffID] = row.Name
			if row.OpenShift {
				open[row.Name] = true
			}
		}
	}
	for n := range open {
		p.OpenShifts = append(p.OpenShifts, n)
	}
	sort.Strings(p.OpenShifts)

	var totalCents int64
	seen := map[int]bool{}
	for _, st := range staff {
		t := hours[st.ID]
		if st.Status != "active" && t == nil {
			continue // inactive and did not work: nothing to pay
		}
		seen[st.ID] = true
		line := payLine(st, t != nil, durHours(t, false), durHours(t, true), weeks)
		// Salaried pay is per period, not by time worked. Say so for someone
		// no longer active; how to prorate is not decided.
		if st.Status != "active" && line.PayType == domain.PaySalaried && line.Gross > 0 {
			line.Note = "Inactive, but this is pay for the full period. Check it before marking paid."
		}
		totalCents += int64(math.Round(line.Gross * 100))
		p.Run.Lines = append(p.Run.Lines, line)
	}
	// Shifts for staff who no longer exist cannot happen (cascade), but
	// keep any hours we could not match visible rather than dropping them.
	for id, t := range hours {
		if !seen[id] {
			p.Run.Lines = append(p.Run.Lines, domain.PayrollLine{StaffID: id, Name: names[id], PayType: domain.PayHourly,
				RegularHours: round2(t.regular.Hours()), OvertimeHours: round2(t.overtime.Hours()), Note: "No pay settings"})
		}
	}
	p.Run.TotalGross = float64(totalCents) / 100
	return p, nil
}

// payTally is a staff member's regular and overtime hours in a period.
type payTally struct{ regular, overtime time.Duration }

func durHours(t *payTally, overtime bool) float64 {
	if t == nil {
		return 0
	}
	if overtime {
		return round2(t.overtime.Hours())
	}
	return round2(t.regular.Hours())
}

// payLine computes one staff member's gross pay. Hours are rounded to the
// hundredth before multiplying, as shown on the pay run.
func payLine(st domain.StaffPay, worked bool, regular, overtime float64, weeks int) domain.PayrollLine {
	l := domain.PayrollLine{StaffID: st.ID, Name: st.Name, RegularHours: regular, OvertimeHours: overtime}
	freq := strings.ToLower(strings.TrimSpace(st.Frequency))
	if st.Wage <= 0 {
		l.PayType = domain.PayHourly
		if freq != "" && freq != "hourly" {
			l.PayType = domain.PaySalaried
		}
		l.Note = "No wage set"
		return l
	}
	switch freq {
	case "hourly":
		l.PayType, l.Rate = domain.PayHourly, st.Wage
		l.Gross = hourlyGross(regular, overtime, st.Wage)
		if !worked {
			l.Note = "No hours"
		}
	case "weekly", "biweekly", "monthly", "salary":
		// Weekly pay as a fraction of the wage.
		part := map[string][2]int64{
			"weekly":   {1, 1},
			"biweekly": {1, 2},
			"monthly":  {12, 52},
			"salary":   {1, 52}, // annual salary
		}[freq]
		wage := domain.Cents(st.Wage)
		l.PayType = domain.PaySalaried
		l.Rate = domain.Dollars(divHalfUp(wage*part[0], part[1]))
		l.Gross = domain.Dollars(divHalfUp(wage*part[0]*int64(weeks), part[1]))
	default:
		l.PayType = domain.PayHourly
		l.Note = fmt.Sprintf("Unknown pay frequency %q", st.Frequency)
	}
	return l
}

// hourlyGross is regular hours at wage plus overtime at OvertimeMultiplier,
// to the cent. It counts hundredths of an hour and whole cents, because in
// floating point a half cent can land just under and be lost (#1372).
func hourlyGross(regular, overtime, wage float64) float64 {
	hundredths := func(hours float64) int64 { return int64(math.Round(hours * 100)) }
	// OvertimeMultiplier as whole tenths, so the sum stays exact.
	const tenths = int64(OvertimeMultiplier * 10)
	return domain.Dollars(divHalfUp(domain.Cents(wage)*(hundredths(regular)*10+hundredths(overtime)*tenths), 1000))
}

// divHalfUp divides nonnegative n by positive d, rounding half up.
func divHalfUp(n, d int64) int64 { return (2*n + d) / (2 * d) }

// hasUnpaidHours reports whether any line has worked hours and no pay.
func hasUnpaidHours(lines []domain.PayrollLine) bool {
	for _, l := range lines {
		if l.RegularHours+l.OvertimeHours > 0 && l.Gross <= 0 {
			return true
		}
	}
	return false
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// Save recomputes and stores a draft pay run. The period must have ended
// and have no open shifts.
func (s *PayrollService) Save(ctx context.Context, workspaceID int, start time.Time, weeks, createdBy int) (domain.PayrollRun, error) {
	if workspaceID <= 0 {
		return domain.PayrollRun{}, ErrNoWorkspace
	}
	if start.Weekday() != time.Monday || weeks < 1 || weeks > 2 {
		return domain.PayrollRun{}, ErrPayPeriod
	}
	// Stamp the shifts before reading them: Create checks the stamp while
	// it holds the pay period lock, so a correction that lands in between
	// refuses the save instead of leaving stale hours in the run (#541).
	stamp, err := s.repo.HoursStamp(ctx, workspaceID, start, start.AddDate(0, 0, 7*weeks-1))
	if err != nil {
		return domain.PayrollRun{}, err
	}
	p, err := s.Preview(ctx, workspaceID, start, weeks)
	if err != nil {
		return domain.PayrollRun{}, err
	}
	p.Run.HoursStamp = stamp
	switch {
	case !p.Ended:
		return domain.PayrollRun{}, ErrPayPeriodOpen
	case len(p.OpenShifts) > 0:
		return domain.PayrollRun{}, ErrOpenShifts
	case hasUnpaidHours(p.Run.Lines):
		return domain.PayrollRun{}, ErrUnpaidHours
	}
	run, err := s.repo.Create(ctx, p.Run, createdBy)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.PayrollRun{}, ErrPayRunExists
	}
	if errors.Is(err, repository.ErrPayRunOverlap) {
		return domain.PayrollRun{}, ErrPayRunOverlap
	}
	if errors.Is(err, repository.ErrHoursChanged) {
		return domain.PayrollRun{}, ErrPayHoursChanged
	}
	return run, err
}

// Runs returns recent pay runs, newest first.
func (s *PayrollService) Runs(ctx context.Context, workspaceID int) ([]domain.PayrollRun, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID, 52)
}

// MarkPaid marks a draft run paid today. repository.ErrNotFound if unknown.
func (s *PayrollService) MarkPaid(ctx context.Context, workspaceID, runID int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	err := s.repo.MarkPaid(ctx, workspaceID, runID, s.Today(ctx))
	if errors.Is(err, repository.ErrUnpaidHours) {
		return ErrUnpaidHours
	}
	if errors.Is(err, repository.ErrStatusChange) {
		return ErrPayRunPaid
	}
	return err
}

// DeleteDraft deletes a draft run. repository.ErrNotFound if unknown.
func (s *PayrollService) DeleteDraft(ctx context.Context, workspaceID, runID int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	err := s.repo.DeleteDraft(ctx, workspaceID, runID)
	if errors.Is(err, repository.ErrStatusChange) {
		return ErrPayRunPaid
	}
	return err
}
