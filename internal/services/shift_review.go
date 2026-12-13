package services

import (
	"errors"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/domain"
)

const (
	// MaxShift is the longest shift a manager can enter.
	MaxShift = 24 * time.Hour
)

// Shift review problems, shown next to the shift.
const (
	IssueStillOpen = "Still clocked in after 12 hours. Add the clock-out time."
	IssueLong      = "Longer than 12 hours. Check the clock-out time."
	IssueOverlap   = "Overlaps another shift for the same person."
)

// ShiftInputError is a problem with a manager's shift times or reason,
// worded for the form.
type ShiftInputError string

func (e ShiftInputError) Error() string { return string(e) }

// ValidateShift checks a corrected or added shift. out may be nil only
// when keepOpen is set (the shift is still in progress). reason must
// explain the change.
func ValidateShift(in time.Time, out *time.Time, keepOpen bool, reason string, now time.Time) error {
	switch {
	case in.After(now):
		return ShiftInputError("The clock-in time can't be in the future.")
	case out == nil && !keepOpen:
		return ShiftInputError("Enter the clock-out time.")
	case out != nil && !out.After(in):
		return ShiftInputError("The clock-out time must be after the clock-in time.")
	case out != nil && out.After(now):
		return ShiftInputError("The clock-out time can't be in the future.")
	case out != nil && out.Sub(in) > MaxShift:
		return ShiftInputError("A shift can't be longer than 24 hours. Split it into two shifts.")
	case len(strings.TrimSpace(reason)) < 3:
		return ShiftInputError("Say why you're changing the hours, for example \"Forgot to clock out\".")
	case len(reason) > 500:
		return ShiftInputError("Keep the reason under 500 characters.")
	}
	return nil
}

// IsShiftInputError reports whether err is a ShiftInputError.
func IsShiftInputError(err error) bool {
	var e ShiftInputError
	return errors.As(err, &e)
}

// ShiftIssues returns the problems with each shift, keyed by entry ID: an
// open shift past LongShift (a missed clock-out; the dashboard uses the
// same limit), a closed shift longer than LongShift, and shifts of the
// same person that overlap.
func ShiftIssues(entries []domain.TimeEntry, now time.Time) map[int][]string {
	out := map[int][]string{}
	add := func(id int, issue string) {
		for _, have := range out[id] {
			if have == issue {
				return
			}
		}
		out[id] = append(out[id], issue)
	}
	sorted := append([]domain.TimeEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].StaffID != sorted[j].StaffID {
			return sorted[i].StaffID < sorted[j].StaffID
		}
		return sorted[i].ClockIn.Before(sorted[j].ClockIn)
	})
	for i, e := range sorted {
		if e.Duration(now) > LongShift {
			if e.Open() {
				add(e.ID, IssueStillOpen)
			} else {
				add(e.ID, IssueLong)
			}
		}
		end := now
		if e.ClockOut != nil {
			end = *e.ClockOut
		}
		for _, next := range sorted[i+1:] {
			if next.StaffID != e.StaffID || !next.ClockIn.Before(end) {
				break
			}
			add(e.ID, IssueOverlap)
			add(next.ID, IssueOverlap)
		}
	}
	return out
}
