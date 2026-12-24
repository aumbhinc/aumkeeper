package services

import (
	"context"
	"sort"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// OvertimeThreshold is the weekly hours after which time counts as overtime
// (US FLSA standard workweek).
const OvertimeThreshold = 40 * time.Hour

// OvertimeRule says when a week's time becomes overtime in one country. The
// overtime rate is OvertimeMultiplier everywhere.
type OvertimeRule struct {
	Weekly time.Duration
	Daily  time.Duration // 0 where only the week counts
}

var overtimeRules = map[string]OvertimeRule{
	// Labour Act 2017 (2074), section 28: 8 hours a day and 48 a week, with
	// overtime at 1.5 times (#1340). An accountant in Nepal should confirm it.
	"NP": {Weekly: 48 * time.Hour, Daily: 8 * time.Hour},
}

// OvertimeRuleFor is the rule of a country (an ISO code); the American one
// where no other is known.
func OvertimeRuleFor(country string) OvertimeRule {
	if r, ok := overtimeRules[country]; ok {
		return r
	}
	return OvertimeRule{Weekly: OvertimeThreshold}
}

// Overtime is the part of a week that is overtime: time past the daily limit
// on each day, or past the weekly one, whichever is more. An hour is never
// counted twice.
func (r OvertimeRule) Overtime(days [7]time.Duration) time.Duration {
	var total, daily time.Duration
	for _, d := range days {
		total += d
		if r.Daily > 0 && d > r.Daily {
			daily += d - r.Daily
		}
	}
	return max(daily, total-r.Weekly, 0)
}

// String says the rule in a sentence: "over 40 hours in a week".
func (r OvertimeRule) String() string {
	week := itoa(int(r.Weekly/time.Hour)) + " hours in a week"
	if r.Daily > 0 {
		return "over " + itoa(int(r.Daily/time.Hour)) + " hours in a day or " + week
	}
	return "over " + week
}

// Timesheet is one week of worked hours, Monday through Sunday, with days
// split at midnight in Location.
type Timesheet struct {
	WeekStart time.Time    // Monday 00:00 in Location
	Days      [7]time.Time // local date labels carried at midnight UTC
	Location  *time.Location
	Rows      []TimesheetRow
	DayTotals [7]time.Duration
	Total     time.Duration
	Overtime  time.Duration
}

// TimesheetRow is one staff member's week.
type TimesheetRow struct {
	StaffID  int
	Name     string
	Daily    [7]time.Duration
	Total    time.Duration
	Overtime time.Duration
	Shifts   int
	// OpenShift is set when a shift in this week has not been clocked out;
	// its hours are counted up to now.
	OpenShift bool
}

// WeekStart returns Monday 00:00 (in loc) of the week containing t.
func WeekStart(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	offset := (int(t.Weekday()) + 6) % 7 // Monday=0 … Sunday=6
	return config.BusinessDayStart(config.BusinessDate(t, loc).AddDate(0, 0, -offset), loc)
}

// WeeklyTimesheet builds a workspace's timesheet for the week containing
// `day`.
func (s *TimeClockService) WeeklyTimesheet(ctx context.Context, workspaceID int, day time.Time, loc *time.Location) (Timesheet, error) {
	if workspaceID <= 0 {
		return Timesheet{}, ErrNoWorkspace
	}
	start := WeekStart(day, loc)
	end := config.BusinessDayStart(config.BusinessDate(start, loc).AddDate(0, 0, 7), loc)
	entries, err := s.entries.Overlapping(ctx, workspaceID, start, end)
	if err != nil {
		return Timesheet{}, err
	}
	return buildTimesheet(entries, start, loc, s.now(), OvertimeRuleFor(config.BusinessCountry(ctx))), nil
}

// buildTimesheet allocates each shift's time to the days it covers. Shifts
// that cross midnight are split; open shifts run until now.
func buildTimesheet(entries []domain.TimeEntry, start time.Time, loc *time.Location, now time.Time, rule OvertimeRule) Timesheet {
	ts := Timesheet{WeekStart: start, Location: loc}
	// Day boundaries via time.Date so DST days are 23 or 25 hours long.
	var bounds [8]time.Time
	first := config.BusinessDate(start, loc)
	for i := range bounds {
		date := first.AddDate(0, 0, i)
		bounds[i] = config.BusinessDayStart(date, loc)
		if i < len(ts.Days) {
			ts.Days[i] = date
		}
	}

	rows := map[int]*TimesheetRow{}
	for _, e := range entries {
		row := rows[e.StaffID]
		if row == nil {
			row = &TimesheetRow{StaffID: e.StaffID, Name: e.StaffName}
			rows[e.StaffID] = row
		}
		end := now
		if e.ClockOut != nil {
			end = *e.ClockOut
		} else {
			row.OpenShift = true
		}
		counted := false
		for d := 0; d < 7; d++ {
			from, to := maxTime(e.ClockIn, bounds[d]), minTime(end, bounds[d+1])
			if to.After(from) {
				row.Daily[d] += to.Sub(from)
				counted = true
			}
		}
		if counted {
			row.Shifts++
		}
	}

	for _, row := range rows {
		for d, v := range row.Daily {
			row.Total += v
			ts.DayTotals[d] += v
		}
		row.Overtime = rule.Overtime(row.Daily)
		ts.Total += row.Total
		ts.Overtime += row.Overtime
		ts.Rows = append(ts.Rows, *row)
	}
	sort.Slice(ts.Rows, func(i, j int) bool {
		if ts.Rows[i].Name != ts.Rows[j].Name {
			return ts.Rows[i].Name < ts.Rows[j].Name
		}
		return ts.Rows[i].StaffID < ts.Rows[j].StaffID
	})
	return ts
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Shifts returns the workspace's shifts that overlap [from, to), with staff
// names, oldest first, for reviewing hours (#428).
func (s *TimeClockService) Shifts(ctx context.Context, workspaceID int, from, to time.Time) ([]domain.TimeEntry, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.entries.Overlapping(ctx, workspaceID, from, to)
}
