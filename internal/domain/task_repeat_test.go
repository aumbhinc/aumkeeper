package domain

import (
	"testing"
	"time"
)

func TestNextTaskDue(t *testing.T) {
	d := func(s string) time.Time {
		v, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	ptr := func(s string) *time.Time { v := d(s); return &v }
	cases := []struct {
		name, repeat, today, want string
		due                       *time.Time
	}{
		{"daily on time", TaskRepeatDaily, "2026-12-10", "2026-12-11", ptr("2026-12-10")},
		{"daily finished late is not overdue", TaskRepeatDaily, "2026-12-10", "2026-12-10", ptr("2026-12-01")},
		{"no due date counts from today", TaskRepeatWeekly, "2026-12-10", "2026-12-17", nil},
		{"weekdays skip the weekend", TaskRepeatWeekdays, "2026-12-11", "2026-12-14", ptr("2026-12-11")},
		{"weekly keeps the weekday when late", TaskRepeatWeekly, "2026-12-10", "2026-12-14", ptr("2026-11-30")},
		{"monthly clamps to the month end", TaskRepeatMonthly, "2027-01-31", "2027-02-28", ptr("2027-01-31")},
		{"monthly returns to the original day", TaskRepeatMonthly, "2027-03-01", "2027-03-31", ptr("2027-01-31")},
	}
	for _, c := range cases {
		got, ok := NextTaskDue(c.due, c.repeat, d(c.today))
		if !ok || got.Format("2006-01-02") != c.want {
			t.Errorf("%s: got %s %v, want %s", c.name, got.Format("2006-01-02"), ok, c.want)
		}
	}
	if _, ok := NextTaskDue(nil, TaskRepeatNone, d("2026-12-10")); ok {
		t.Error("a one-off task has no next occurrence")
	}
	if _, ok := NextTaskDue(nil, "hourly", d("2026-12-10")); ok {
		t.Error("unknown repeat values have no next occurrence")
	}
}
