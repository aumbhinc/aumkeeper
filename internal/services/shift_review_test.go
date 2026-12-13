package services

import (
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestValidateShift(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	at := func(h int) *time.Time { v := now.Add(time.Duration(h) * time.Hour); return &v }
	in := now.Add(-30 * time.Hour)
	cases := []struct {
		name     string
		in       time.Time
		out      *time.Time
		keepOpen bool
		reason   string
		ok       bool
	}{
		{"overnight shift", now.Add(-14 * time.Hour), at(-6), false, "Forgot to clock out", true},
		{"still open, kept open", now.Add(-2 * time.Hour), nil, true, "Clocked in late", true},
		{"missing clock-out", in, nil, false, "Forgot", false},
		{"out before in", in, &in, false, "Typo", false},
		{"future clock-in", now.Add(time.Hour), at(2), false, "Typo", false},
		{"future clock-out", now.Add(-time.Hour), at(1), false, "Typo", false},
		{"longer than a day", in, at(-5), false, "Double shift", false},
		{"no reason", now.Add(-8 * time.Hour), at(-1), false, "  ", false},
	}
	for _, c := range cases {
		err := ValidateShift(c.in, c.out, c.keepOpen, c.reason, now)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil && !IsShiftInputError(err) {
			t.Errorf("%s: %v is not a ShiftInputError", c.name, err)
		}
	}
}

func TestShiftIssues(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ptr := func(t time.Time) *time.Time { return &t }
	entries := []domain.TimeEntry{
		{ID: 1, StaffID: 7, ClockIn: now.Add(-20 * time.Hour)},                                          // missed clock-out
		{ID: 2, StaffID: 8, ClockIn: now.Add(-30 * time.Hour), ClockOut: ptr(now.Add(-16 * time.Hour))}, // 14h
		{ID: 3, StaffID: 9, ClockIn: now.Add(-10 * time.Hour), ClockOut: ptr(now.Add(-4 * time.Hour))},
		{ID: 4, StaffID: 9, ClockIn: now.Add(-6 * time.Hour), ClockOut: ptr(now.Add(-2 * time.Hour))}, // overlaps 3
		{ID: 5, StaffID: 10, ClockIn: now.Add(-9 * time.Hour), ClockOut: ptr(now.Add(-1 * time.Hour))},
		{ID: 6, StaffID: 11, ClockIn: now.Add(-1 * time.Hour)}, // on shift, fine
	}
	got := ShiftIssues(entries, now)
	want := map[int]string{1: IssueStillOpen, 2: IssueLong, 3: IssueOverlap, 4: IssueOverlap}
	for id, issue := range want {
		if len(got[id]) != 1 || got[id][0] != issue {
			t.Errorf("shift %d: issues %v, want [%s]", id, got[id], issue)
		}
	}
	for _, id := range []int{5, 6} {
		if len(got[id]) != 0 {
			t.Errorf("shift %d: unexpected issues %v", id, got[id])
		}
	}
}
