package services

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
)

// Coverage warnings shown before a week is published (#429).
const (
	// WarnOverlap: one person is booked twice at the same time. Must be fixed.
	WarnOverlap = "overlap"
	// WarnInactive: a shift belongs to someone no longer on the team, so
	// nobody will actually work it. Must be fixed.
	WarnInactive = "inactive"
	// WarnEmptyDay: nobody is scheduled that day. Fine if the business is
	// closed, so the manager may acknowledge it.
	WarnEmptyDay = "empty-day"
	// WarnOvertime: someone is scheduled for more than OvertimeThreshold
	// hours in the week (#1738). The owner's call, so it is acknowledged.
	WarnOvertime = "overtime"
)

// ScheduleWarning is a staffing problem in a week. Blocking warnings must
// be fixed before publishing; the others must be acknowledged.
type ScheduleWarning struct {
	Key      string // stable ID for acknowledging, e.g. "empty-day:2026-12-20"
	Kind     string
	Message  string
	Blocking bool
	ShiftIDs []int // shifts to edit, for blocking warnings
	// Suggestion is one way out of it, with the shift to change.
	Suggestion      string
	SuggestionShift int
}

var (
	// ErrScheduleBlocked is returned when a week has warnings that must be fixed.
	ErrScheduleBlocked = errors.New("the schedule has problems to fix before publishing")
	// ErrScheduleUnacknowledged is returned when a warning was neither fixed
	// nor acknowledged.
	ErrScheduleUnacknowledged = errors.New("acknowledge each warning before publishing")
)

func shiftLabel(sh domain.Shift, loc *time.Location) string {
	s, e := sh.Start.In(loc), sh.End.In(loc)
	return s.Format("Mon ") + clockLabel(s) + "–" + clockLabel(e)
}

func clockLabel(t time.Time) string {
	if t.Minute() == 0 {
		return t.Format("3pm")
	}
	return t.Format("3:04pm")
}

// CoverageWarnings checks the week starting at start (a Monday in loc). A
// shift that starts late Sunday of the previous week and runs past
// midnight counts for overlaps.
func (s *ScheduleService) CoverageWarnings(ctx context.Context, workspaceID int, start time.Time, loc *time.Location) ([]ScheduleWarning, error) {
	// Shifts and rest are at most 24 hours each, and a Sunday can close up
	// to 24 hours into Monday, so two days each side hold every shift that
	// can matter to this week.
	shifts, err := s.repo.List(ctx, workspaceID, 0, start.AddDate(0, 0, -2), start.AddDate(0, 0, 9), false)
	if err != nil {
		return nil, err
	}
	staff, err := s.Team(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rules, err := s.Rules(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return weekWarnings(shifts, staff, rules, start, loc, s.now()), nil
}

// weekWarnings is everything to look at before publishing. A business that
// saved its open hours is told about uncovered hours instead of empty days,
// so a day it is closed is not a warning. shifts holds the days around the
// week too: they fill open hours and take up people's time, but are not
// part of the week's hours or of what is published.
func weekWarnings(shifts []domain.Shift, staff []StaffPay, rules domain.ScheduleRules, start time.Time, loc *time.Location, now time.Time) []ScheduleWarning {
	var out, week = []ScheduleWarning(nil), []domain.Shift(nil)
	for _, sh := range shifts {
		if !sh.Start.Before(start.AddDate(0, 0, -1)) && sh.Start.Before(start.AddDate(0, 0, 7)) {
			week = append(week, sh)
		}
	}
	if rules.Saved {
		out = overlapsIntoNextWeek(shifts, start, loc)
	}
	for _, w := range coverageWarnings(week, staff, start, loc) {
		if w.Kind == WarnEmptyDay && rules.Saved {
			continue
		}
		if w.Kind == WarnOvertime {
			id, _ := strconv.Atoi(strings.Split(w.Key, ":")[1])
			w.Suggestion, w.SuggestionShift, _ = suggestCover(id, shifts, staff, rules, start, loc, now)
		}
		out = append(out, w)
	}
	return append(out, ruleWarnings(shifts, staff, rules, start, loc, now)...)
}

// overlapWarning says a person is booked for a and b at once.
func overlapWarning(a, b domain.Shift, loc *time.Location) ScheduleWarning {
	return ScheduleWarning{
		Key: "overlap:" + itoa(a.ID) + "-" + itoa(b.ID), Kind: WarnOverlap, Blocking: true,
		Message:  a.StaffName + " is booked twice: " + shiftLabel(a, loc) + " and " + shiftLabel(b, loc) + ". Change or delete one.",
		ShiftIDs: []int{a.ID, b.ID},
	}
}

func coverageWarnings(shifts []domain.Shift, staff []StaffPay, start time.Time, loc *time.Location) []ScheduleWarning {
	var out []ScheduleWarning
	active, hourly := map[int]bool{}, map[int]bool{}
	for _, p := range staff {
		active[p.ID], hourly[p.ID] = p.Active, p.Hourly
	}
	inWeek := func(sh domain.Shift) bool { return !sh.Start.Before(start) }

	// Overlaps, per person, in start order.
	byStaff := map[int][]domain.Shift{}
	var ids []int
	for _, sh := range shifts {
		if _, seen := byStaff[sh.StaffID]; !seen {
			ids = append(ids, sh.StaffID)
		}
		byStaff[sh.StaffID] = append(byStaff[sh.StaffID], sh)
	}
	sort.Ints(ids)
	for _, id := range ids {
		list := byStaff[id]
		sort.Slice(list, func(i, j int) bool { return list[i].Start.Before(list[j].Start) })
		for i := range list {
			for j := i + 1; j < len(list) && list[j].Start.Before(list[i].End); j++ {
				a, b := list[i], list[j]
				if !inWeek(a) && !inWeek(b) {
					continue
				}
				out = append(out, overlapWarning(a, b, loc))
			}
		}
	}

	// Shifts for people who have left the team.
	for _, id := range ids {
		if active[id] {
			continue
		}
		var gone []int
		var name string
		for _, sh := range byStaff[id] {
			if inWeek(sh) {
				gone, name = append(gone, sh.ID), sh.StaffName
			}
		}
		if len(gone) > 0 {
			n := "1 shift"
			if len(gone) > 1 {
				n = itoa(len(gone)) + " shifts"
			}
			out = append(out, ScheduleWarning{
				Key: "inactive:" + itoa(id), Kind: WarnInactive, Blocking: true, ShiftIDs: gone,
				Message: name + " is no longer active but has " + n + " this week, so nobody would work " +
					map[bool]string{true: "it", false: "them"}[len(gone) == 1] + ". Give them to someone else or delete them.",
			})
		}
	}

	// People scheduled past the weekly overtime line. The week's hours are
	// those of the shifts that start in it, as on the week view.
	for _, id := range ids {
		if !active[id] {
			continue // already told to give these shifts to someone else
		}
		var total time.Duration
		var name string
		for _, sh := range byStaff[id] {
			if inWeek(sh) {
				total, name = total+sh.End.Sub(sh.Start), sh.StaffName
			}
		}
		if total <= OvertimeThreshold {
			continue
		}
		msg := name + " is scheduled " + hoursNumber(total) + " hours this week, " + hoursNumber(total-OvertimeThreshold) +
			" over " + hoursNumber(OvertimeThreshold) + "."
		if hourly[id] {
			msg += " Overtime pay may apply."
		}
		// The hours are part of the key: accepting 41 hours is not accepting
		// 61, if more shifts arrive before the owner presses Publish.
		out = append(out, ScheduleWarning{Key: WarnOvertime + ":" + itoa(id) + ":" + itoa(int(total.Minutes())), Kind: WarnOvertime, Message: msg})
	}

	// Days with nobody on, once the week has any shifts at all.
	var covered [7]bool
	scheduled := false
	first := dateOnly(start.In(loc))
	for _, sh := range shifts {
		if !inWeek(sh) {
			continue
		}
		scheduled = true
		day := int(dateOnly(sh.Start.In(loc)).Sub(first).Hours() / 24)
		if day >= 0 && day < 7 {
			covered[day] = true
		}
	}
	if scheduled {
		for i, ok := range covered {
			if !ok {
				d := start.AddDate(0, 0, i)
				out = append(out, ScheduleWarning{
					Key: WarnEmptyDay + ":" + d.Format(time.DateOnly), Kind: WarnEmptyDay,
					Message: "Nobody is scheduled on " + d.Format("Monday, Jan 2") + ". Fine if you're closed that day.",
				})
			}
		}
	}
	return out
}

// hoursNumber is a length of time in hours: "40", "57.75", "0.5".
func hoursNumber(d time.Duration) string {
	h := strconv.FormatFloat(d.Hours(), 'f', 2, 64)
	if strings.Contains(h, ".") {
		h = strings.TrimRight(strings.TrimRight(h, "0"), ".")
	}
	return h
}

// dateOnly is t's calendar date at midnight UTC, so day differences
// ignore daylight-saving changes.
func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// PublishResult says what a publish did.
type PublishResult struct {
	Published   int
	Publication *domain.SchedulePublication
}

// Publish makes the week's drafts visible to staff and records who
// published, when, and which warnings they acknowledged. It refuses while
// a blocking warning remains (ErrScheduleBlocked) or a warning was not
// acknowledged (ErrScheduleUnacknowledged). Publishing again with nothing
// new changes and records nothing.
func (s *ScheduleService) Publish(ctx context.Context, workspaceID int, start time.Time, loc *time.Location, acknowledged []string, actorID int, actorEmail string) (PublishResult, error) {
	warnings, err := s.CoverageWarnings(ctx, workspaceID, start, loc)
	if err != nil {
		return PublishResult{}, err
	}
	ack := map[string]bool{}
	for _, k := range acknowledged {
		ack[k] = true
	}
	var accepted []string
	for _, w := range warnings {
		switch {
		case w.Blocking:
			return PublishResult{}, ErrScheduleBlocked
		case !ack[w.Key]:
			return PublishResult{}, ErrScheduleUnacknowledged
		}
		accepted = append(accepted, w.Message)
	}
	rec := domain.SchedulePublication{WeekStart: start, ActorEmail: actorEmail, Acknowledged: accepted}
	n, err := s.repo.Publish(ctx, workspaceID, start, start.AddDate(0, 0, 7), rec, actorID)
	if err != nil || n == 0 {
		return PublishResult{Published: n}, err
	}
	last, err := s.repo.LastPublication(ctx, workspaceID, start)
	return PublishResult{Published: n, Publication: last}, err
}

// LastPublication is the latest publication of the week starting at start.
func (s *ScheduleService) LastPublication(ctx context.Context, workspaceID int, start time.Time) (*domain.SchedulePublication, error) {
	return s.repo.LastPublication(ctx, workspaceID, start)
}
