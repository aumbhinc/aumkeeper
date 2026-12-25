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
		got, _, ok := NextTaskDue(c.due, c.repeat, 0, d(c.today))
		if !ok || got.Format("2006-01-02") != c.want {
			t.Errorf("%s: got %s %v, want %s", c.name, got.Format("2006-01-02"), ok, c.want)
		}
	}
	if _, _, ok := NextTaskDue(nil, TaskRepeatNone, 0, d("2026-12-10")); ok {
		t.Error("a one-off task has no next occurrence")
	}
	if _, _, ok := NextTaskDue(nil, "hourly", 0, d("2026-12-10")); ok {
		t.Error("unknown repeat values have no next occurrence")
	}
}

// A monthly task keeps its own day of the month across short months (#1691):
// each date is worked out from the one before it, as when tasks are finished.
func TestMonthlyTaskKeepsItsDay(t *testing.T) {
	d := func(s string) time.Time {
		v, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		name, due string
		day       int      // stored on the first task; 0 for tasks from before
		finished  []string // the day each task is finished; "" on its due date
		want      []string
	}{
		{"the 31st", "2027-01-31", 0, []string{"", "", "", "", ""}, []string{"2027-02-28", "2027-03-31", "2027-04-30", "2027-05-31", "2027-06-30"}},
		{"the 31st in a leap year", "2028-01-31", 0, []string{"", "", ""}, []string{"2028-02-29", "2028-03-31", "2028-04-30"}},
		{"the 30th", "2027-01-30", 0, []string{"", "", ""}, []string{"2027-02-28", "2027-03-30", "2027-04-30"}},
		{"the 29th", "2027-01-29", 0, []string{"", ""}, []string{"2027-02-28", "2027-03-29"}},
		{"over the new year", "2027-11-30", 31, []string{"", "", ""}, []string{"2027-12-31", "2028-01-31", "2028-02-29"}},
		{"finished late", "2027-01-31", 0, []string{"2027-02-10", "2027-04-02", ""}, []string{"2027-02-28", "2027-04-30", "2027-05-31"}},
		{"finished early", "2027-01-31", 0, []string{"2027-01-05", "2027-02-01", "2027-03-01"}, []string{"2027-02-28", "2027-03-31", "2027-04-30"}},
		{"a day every month has", "2027-01-15", 0, []string{"", ""}, []string{"2027-02-15", "2027-03-15"}},
		{"an older task keeps the day of its own date", "2027-02-28", 0, []string{"", ""}, []string{"2027-03-28", "2027-04-28"}},
		{"a date moved without the stored day wins", "2027-03-15", 31, []string{"", ""}, []string{"2027-04-15", "2027-05-15"}},
	} {
		due, day := d(c.due), c.day
		for i, on := range c.finished {
			today := due
			if on != "" {
				today = d(on)
			}
			var ok bool
			due, day, ok = NextTaskDue(&due, TaskRepeatMonthly, day, today)
			if !ok || due.Format(time.DateOnly) != c.want[i] {
				t.Errorf("%s: date %d is %s, want %s", c.name, i+1, due.Format(time.DateOnly), c.want[i])
				break
			}
		}
	}
	if _, day, _ := NextTaskDue(nil, TaskRepeatMonthly, 0, d("2027-01-31")); day != 31 {
		t.Errorf("without a due date the day comes from today: got %d, want 31", day)
	}
	due := d("2027-02-28")
	if _, day, _ := NextTaskDue(&due, TaskRepeatWeekly, 31, due); day != 0 {
		t.Errorf("only monthly tasks keep a day: got %d", day)
	}
}
