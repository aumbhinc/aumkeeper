package services

import (
	"context"
	"sort"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// OvertimeWatchHours is the weekly hours at which a staff member appears
// on the executive overtime watch list, before they reach overtime.
const OvertimeWatchHours = 32 * time.Hour

// OvertimeMultiplier is the pay rate for overtime hours (time and a half).
const OvertimeMultiplier = 1.5

// TopStaffLimit is how many staff the executive "most hours" list shows.
const TopStaffLimit = 5

// ExecutiveService builds the owner's week-at-a-glance summary from staff,
// time clock and customer records.
type ExecutiveService struct {
	staff     repository.StaffRepository
	entries   repository.TimeEntryRepository
	customers repository.CustomerRepository
	now       func() time.Time
}

func NewExecutiveService(staff repository.StaffRepository, entries repository.TimeEntryRepository, customers repository.CustomerRepository) *ExecutiveService {
	return &ExecutiveService{staff: staff, entries: entries, customers: customers, now: time.Now}
}

// ExecutiveSummary compares this week so far with the same stretch of
// last week (Monday 00:00 up to the same weekday and time).
type ExecutiveSummary struct {
	Now       time.Time
	WeekStart time.Time
	// Elapsed is the share of this week that has passed, 0 to 1.
	Elapsed float64

	ActiveStaff int
	OnClock     int

	ThisWeek Timesheet
	// LastWeek stops at the same point in the week as now, for fair
	// comparisons; LastWeekFull is all of last week, for daily context.
	LastWeek     Timesheet
	LastWeekFull Timesheet

	// Labor cost estimates at current pay rates; see LaborCost.
	LaborCost     float64
	LastLaborCost float64
	// Unpriced counts hourly staff with hours this week but no wage set,
	// so their time is missing from LaborCost.
	Unpriced int

	Customers        int
	NewCustomers     int
	LastNewCustomers int

	// OvertimeWatch is staff at or over OvertimeWatchHours this week, most
	// hours first.
	OvertimeWatch []TimesheetRow
	// TopStaff is the staff with the most hours this week.
	TopStaff []TimesheetRow
}

// Summary builds the executive summary for a workspace. Week boundaries
// and days follow loc.
func (s *ExecutiveService) Summary(ctx context.Context, workspaceID int, loc *time.Location) (ExecutiveSummary, error) {
	if workspaceID <= 0 {
		return ExecutiveSummary{}, ErrNoWorkspace
	}
	now := s.now().In(loc)
	start := WeekStart(now, loc)
	end := time.Date(start.Year(), start.Month(), start.Day()+7, 0, 0, 0, 0, loc)
	lastStart := time.Date(start.Year(), start.Month(), start.Day()-7, 0, 0, 0, 0, loc)
	lastNow := lastStart.Add(now.Sub(start))

	sum := ExecutiveSummary{
		Now:       now,
		WeekStart: start,
		Elapsed:   float64(now.Sub(start)) / float64(end.Sub(start)),
	}

	rates, err := s.staff.PayRates(ctx, workspaceID)
	if err != nil {
		return ExecutiveSummary{}, err
	}
	for _, r := range rates {
		if isActive(r.Status) {
			sum.ActiveStaff++
		}
	}

	open, err := s.entries.OpenShifts(ctx, workspaceID)
	if err != nil {
		return ExecutiveSummary{}, err
	}
	sum.OnClock = len(open)

	if sum.ThisWeek, err = s.weekToDate(ctx, workspaceID, start, now, loc); err != nil {
		return ExecutiveSummary{}, err
	}
	if sum.LastWeek, err = s.weekToDate(ctx, workspaceID, lastStart, lastNow, loc); err != nil {
		return ExecutiveSummary{}, err
	}
	if sum.LastWeekFull, err = s.weekToDate(ctx, workspaceID, lastStart, start, loc); err != nil {
		return ExecutiveSummary{}, err
	}

	sum.LaborCost, sum.Unpriced = LaborCost(sum.ThisWeek, rates, sum.Elapsed)
	sum.LastLaborCost, _ = LaborCost(sum.LastWeek, rates, sum.Elapsed)

	customers, err := s.customers.List(ctx, workspaceID)
	if err != nil {
		return ExecutiveSummary{}, err
	}
	sum.Customers = len(customers)
	for _, c := range customers {
		switch {
		case !c.CreatedAt.Before(start) && !c.CreatedAt.After(now):
			sum.NewCustomers++
		case !c.CreatedAt.Before(lastStart) && c.CreatedAt.Before(lastNow):
			sum.LastNewCustomers++
		}
	}

	rows := append([]TimesheetRow(nil), sum.ThisWeek.Rows...)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Total > rows[j].Total })
	for _, r := range rows {
		if r.Total >= OvertimeWatchHours {
			sum.OvertimeWatch = append(sum.OvertimeWatch, r)
		}
	}
	for _, r := range rows {
		if len(sum.TopStaff) == TopStaffLimit || r.Total <= 0 {
			break
		}
		sum.TopStaff = append(sum.TopStaff, r)
	}
	return sum, nil
}

// weekToDate is the timesheet for the week starting at start, counting
// only time before cutoff.
func (s *ExecutiveService) weekToDate(ctx context.Context, workspaceID int, start, cutoff time.Time, loc *time.Location) (Timesheet, error) {
	entries, err := s.entries.Overlapping(ctx, workspaceID, start, cutoff)
	if err != nil {
		return Timesheet{}, err
	}
	for i, e := range entries {
		if e.ClockOut != nil && e.ClockOut.After(cutoff) {
			c := cutoff
			entries[i].ClockOut = &c
		}
	}
	return buildTimesheet(entries, start, loc, cutoff), nil
}

// LaborCost estimates what a week of work costs at current pay rates:
// hourly staff are paid for their hours (overtime at OvertimeMultiplier),
// and active salaried staff for `elapsed` (0 to 1) of their weekly pay.
// It also returns how many hourly staff had hours but no wage set.
func LaborCost(ts Timesheet, rates map[int]domain.PayRate, elapsed float64) (cost float64, unpriced int) {
	for _, row := range ts.Rows {
		r, ok := rates[row.StaffID]
		if !ok || r.Frequency != "hourly" {
			continue
		}
		if r.Wage <= 0 {
			if row.Total > 0 {
				unpriced++
			}
			continue
		}
		regular := (row.Total - row.Overtime).Hours()
		cost += r.Wage * (regular + OvertimeMultiplier*row.Overtime.Hours())
	}
	for _, r := range rates {
		if isActive(r.Status) {
			cost += WeeklyPay(r) * elapsed
		}
	}
	return cost, unpriced
}

// WeeklyPay is a salaried staff member's pay for one week; 0 for hourly
// staff, whose pay depends on hours worked. An unset frequency is treated
// as monthly, the default for new staff.
func WeeklyPay(r domain.PayRate) float64 {
	switch r.Frequency {
	case "hourly":
		return 0
	case "weekly":
		return r.Wage
	case "biweekly":
		return r.Wage / 2
	case "salary":
		return r.Wage / 52
	default: // "monthly" or unset
		return r.Wage * 12 / 52
	}
}

func isActive(status string) bool { return status == "" || status == "active" }
