package services

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/domain"
)

// Repeating a day's shifts, or one shift, on other days (#1738). Copies are
// drafts. A copy is left out when its person already has a shift at any of
// the same time, so nothing on the schedule is replaced and repeating
// twice adds nothing the second time.

var (
	// ErrNothingToRepeat is returned when the chosen day has no shifts.
	ErrNothingToRepeat = errors.New("no shifts to repeat")
	// ErrRepeatNoDays is returned when no other day was chosen.
	ErrRepeatNoDays = errors.New("choose at least one other day")
	// ErrRepeatBadDate is returned when a chosen day isn't a date.
	ErrRepeatBadDate = errors.New("one of the days isn't a date")
	// ErrRepeatTooManyDays is returned past maxRepeatDays days.
	ErrRepeatTooManyDays = errors.New("too many days in one repeat")
)

// maxRepeatDays is how many days one repeat may fill: two months.
const maxRepeatDays = 62

// RepeatInput says what to repeat and where, as sent by the form.
type RepeatInput struct {
	WorkspaceID int
	Day         string   // every shift starting this day (2026-12-21), or
	ShiftID     int      // this one shift
	To          []string // the days to repeat on
}

// RepeatResult says what a repeat did.
type RepeatResult struct {
	Batch   int // the step's number, for undo; 0 when nothing was added
	Added   int
	Skipped int // left out: the person already works then, or has left
}

// RepeatDay is one day the shifts could be repeated on.
type RepeatDay struct {
	Date    time.Time
	Adds    int     // copies that fit when this day is chosen
	Hours   float64 // their hours
	Busy    int     // left out: the person already works then
	Gone    int     // left out: the person is no longer on the team
	Already int     // shifts on the day now
	// AfterAdds and AfterHours are what the day gets when the day before
	// it is chosen too. They are lower only when one of that day's copies
	// runs past midnight into one of this day's.
	AfterAdds  int
	AfterHours float64
}

// RepeatPlan is what the repeat form shows before anything is added.
type RepeatPlan struct {
	From   time.Time      // the source day, at midnight
	Source []domain.Shift // what would be repeated
	Hours  float64
	Days   []RepeatDay // the other days of the week on screen
}

// calendarDay is a date with no clock or zone attached (midnight UTC), so
// counting days between two of them never meets a clock change, and a zone
// whose clocks skip midnight loses no day.
func calendarDay(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func parseCalendarDay(v string) (time.Time, bool) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(v))
	return d, err == nil && d.Year() >= 2000 && d.Year() <= 2100
}

// repeatSource finds the day (a calendarDay) and the shifts to repeat.
func (s *ScheduleService) repeatSource(ctx context.Context, workspaceID int, day string, shiftID int, loc *time.Location) (time.Time, []domain.Shift, error) {
	if shiftID > 0 {
		sh, err := s.Get(ctx, workspaceID, shiftID)
		if err != nil {
			return time.Time{}, nil, err
		}
		l := sh.Start.In(loc)
		return calendarDay(l.Year(), l.Month(), l.Day()), []domain.Shift{sh}, nil
	}
	from, ok := parseCalendarDay(day)
	if !ok {
		return time.Time{}, nil, ErrNothingToRepeat
	}
	shifts, err := s.repo.List(ctx, workspaceID, 0, time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc),
		time.Date(from.Year(), from.Month(), from.Day()+1, 0, 0, 0, 0, loc), false)
	if err != nil {
		return time.Time{}, nil, err
	}
	if len(shifts) == 0 {
		return from, nil, ErrNothingToRepeat
	}
	return from, shifts, nil
}

// repeatTargets reads the chosen days as calendarDays: valid dates other
// than the source day, each once, in order. ok is false when something
// isn't a date.
func repeatTargets(to []string, from time.Time) (days []time.Time, ok bool) {
	seen := map[string]bool{from.Format(time.DateOnly): true}
	ok = true
	for _, v := range to {
		if strings.TrimSpace(v) == "" {
			continue // an empty "another date" box
		}
		d, valid := parseCalendarDay(v)
		if !valid {
			ok = false
			continue
		}
		if key := d.Format(time.DateOnly); !seen[key] {
			seen[key] = true
			days = append(days, d)
		}
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	return days, ok
}

// repeatCopy moves a shift from one day to another, keeping its local
// clock times: an overnight shift still ends the next morning,
// and a clock change doesn't move anyone's start. ok is false for a copy
// that can't exist, such as a 24-hour shift on the day clocks go back.
func repeatCopy(sh domain.Shift, from, to time.Time, loc *time.Location) (cp domain.Shift, ok bool) {
	days := int(dateOnly(to).Sub(dateOnly(from)).Hours() / 24)
	ls, le := sh.Start.In(loc), sh.End.In(loc)
	ns := time.Date(ls.Year(), ls.Month(), ls.Day()+days, ls.Hour(), ls.Minute(), 0, 0, loc)
	ne := time.Date(le.Year(), le.Month(), le.Day()+days, le.Hour(), le.Minute(), 0, 0, loc)
	cp = domain.Shift{WorkspaceID: sh.WorkspaceID, StaffID: sh.StaffID, StaffName: sh.StaffName,
		Start: ns, End: ne, Position: sh.Position, Notes: sh.Notes}
	return cp, ne.After(ns) && ne.Sub(ns) <= 24*time.Hour
}

// Repeat copies a day's shifts, or one shift, onto the chosen days as
// drafts, in one step that UndoRepeat can take back.
func (s *ScheduleService) Repeat(ctx context.Context, in RepeatInput, loc *time.Location, userID int) (RepeatResult, error) {
	from, source, err := s.repeatSource(ctx, in.WorkspaceID, in.Day, in.ShiftID, loc)
	if err != nil {
		return RepeatResult{}, err
	}
	targets, ok := repeatTargets(in.To, from)
	switch {
	case !ok:
		return RepeatResult{}, ErrRepeatBadDate
	case len(targets) == 0:
		return RepeatResult{}, ErrRepeatNoDays
	case len(targets) > maxRepeatDays:
		return RepeatResult{}, ErrRepeatTooManyDays
	}
	// Day by day, earliest first: the order CopyDrafts adds them in, so a
	// copy that would run into an earlier one of the same step is left out.
	var copies []domain.Shift
	total := 0
	for _, day := range targets {
		for _, sh := range source {
			total++
			if cp, ok := repeatCopy(sh, from, day, loc); ok {
				cp.WorkspaceID = in.WorkspaceID
				copies = append(copies, cp)
			}
		}
	}
	batch, added, err := s.repo.CopyDrafts(ctx, in.WorkspaceID, copies, userID)
	if err != nil {
		return RepeatResult{}, err
	}
	res := RepeatResult{Added: len(added), Skipped: total - len(added)}
	if len(added) > 0 {
		res.Batch = batch
	}
	return res, nil
}

// PlanRepeat previews repeating a day or a shift on the other days of the
// week starting at weekStart: what each day would get, and what would be
// left out because the person already works then or has left the team.
func (s *ScheduleService) PlanRepeat(ctx context.Context, workspaceID int, day string, shiftID int, weekStart time.Time, loc *time.Location) (RepeatPlan, error) {
	from, source, err := s.repeatSource(ctx, workspaceID, day, shiftID, loc)
	if err != nil {
		return RepeatPlan{}, err
	}
	plan := RepeatPlan{From: from, Source: source}
	for _, sh := range source {
		plan.Hours += sh.Hours()
	}
	staff, err := s.Team(ctx, workspaceID)
	if err != nil {
		return plan, err
	}
	active := map[int]bool{}
	for _, p := range staff {
		active[p.ID] = p.Active
	}
	// A day on either side: a copy can overlap an overnight shift from the
	// day before, or run into the day after.
	existing, err := s.repo.List(ctx, workspaceID, 0, weekStart.AddDate(0, 0, -1), weekStart.AddDate(0, 0, 8), false)
	if err != nil {
		return plan, err
	}
	clash := func(cp domain.Shift, with []domain.Shift) bool {
		for _, o := range with {
			if o.StaffID == cp.StaffID && o.Overlaps(cp) {
				return true
			}
		}
		return false
	}
	var dayBefore []domain.Shift // the copies the day before would get
	for i := 0; i < 7; i++ {
		d := weekStart.AddDate(0, 0, i)
		if d.Format(time.DateOnly) == from.Format(time.DateOnly) {
			dayBefore = nil // the source day's shifts are on the schedule already
			continue
		}
		rd := RepeatDay{Date: d}
		next := d.AddDate(0, 0, 1)
		for _, e := range existing {
			if !e.Start.Before(d) && e.Start.Before(next) {
				rd.Already++
			}
		}
		var alone, after []domain.Shift
		for _, sh := range source {
			cp, ok := repeatCopy(sh, from, d, loc)
			if !active[sh.StaffID] {
				rd.Gone++
				continue
			}
			if !ok || clash(cp, existing) {
				rd.Busy++
				continue
			}
			if clash(cp, alone) {
				rd.Busy++
			} else {
				alone = append(alone, cp)
				rd.Adds++
				rd.Hours += cp.Hours()
			}
			if !clash(cp, dayBefore) && !clash(cp, after) {
				after = append(after, cp)
				rd.AfterAdds++
				rd.AfterHours += cp.Hours()
			}
		}
		dayBefore = alone
		plan.Days = append(plan.Days, rd)
	}
	return plan, nil
}

// Repeated returns the shifts a repeat added that are still on the
// schedule, for its confirmation.
func (s *ScheduleService) Repeated(ctx context.Context, workspaceID, batch int) ([]domain.Shift, error) {
	if batch <= 0 {
		return nil, nil
	}
	return s.repo.CopyBatch(ctx, workspaceID, batch)
}

// UndoRepeat takes a repeat back: it removes the shifts that step added
// that are still drafts and unchanged, and says how many it removed and
// how many it kept because someone has published or edited them since.
func (s *ScheduleService) UndoRepeat(ctx context.Context, workspaceID, batch int) (removed, kept int, err error) {
	if batch <= 0 {
		return 0, 0, nil
	}
	return s.repo.UndoCopy(ctx, workspaceID, batch)
}
