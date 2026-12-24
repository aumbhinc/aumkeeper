package services

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func chicago(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func shift(staffID int, name string, in, out time.Time) domain.TimeEntry {
	e := domain.TimeEntry{StaffID: staffID, StaffName: name, ClockIn: in}
	if !out.IsZero() {
		e.ClockOut = &out
	}
	return e
}

func TestWeekStart(t *testing.T) {
	loc := chicago(t)
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, loc)
	for _, d := range []time.Time{
		monday,
		time.Date(2026, 12, 9, 15, 0, 0, 0, loc),
		time.Date(2026, 12, 13, 23, 59, 0, 0, loc), // Sunday
	} {
		if got := WeekStart(d, loc); !got.Equal(monday) {
			t.Errorf("WeekStart(%s) = %s, want %s", d, got, monday)
		}
	}
	// 03:00 UTC Monday is still Sunday evening in Chicago.
	if got := WeekStart(time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC), loc); !got.Equal(monday) {
		t.Errorf("timezone not applied: got %s", got)
	}
}

func TestBuildTimesheet(t *testing.T) {
	loc := chicago(t)
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, loc) }
	start := at(7, 0, 0) // Monday Dec 7
	now := at(11, 12, 0) // Friday noon

	entries := []domain.TimeEntry{
		// Jane: 9h Mon–Thu, and an open shift since 08:00 Friday (4h so far).
		shift(1, "Jane Doe", at(7, 8, 0), at(7, 17, 0)),
		shift(1, "Jane Doe", at(8, 8, 0), at(8, 17, 0)),
		shift(1, "Jane Doe", at(9, 8, 0), at(9, 17, 0)),
		shift(1, "Jane Doe", at(10, 8, 0), at(10, 17, 0)),
		shift(1, "Jane Doe", at(11, 8, 0), time.Time{}),
		// Raj: overnight Tue 22:00 → Wed 06:30, split across the two days.
		shift(2, "Raj Patel", at(8, 22, 0), at(9, 6, 30)),
		// Ana: started Sunday of the previous week at 20:00; only Monday counts.
		shift(3, "Ana Lopez", at(6, 20, 0), at(7, 2, 0)),
	}
	ts := buildTimesheet(entries, start, loc, now, OvertimeRuleFor("US"))

	if len(ts.Rows) != 3 || ts.Rows[0].Name != "Ana Lopez" || ts.Rows[1].Name != "Jane Doe" {
		t.Fatalf("rows not sorted by name: %+v", ts.Rows)
	}
	ana, jane, raj := ts.Rows[0], ts.Rows[1], ts.Rows[2]

	if jane.Total != 40*time.Hour || jane.Overtime != 0 || !jane.OpenShift || jane.Daily[4] != 4*time.Hour {
		t.Errorf("jane: %+v", jane)
	}
	if raj.Daily[1] != 2*time.Hour || raj.Daily[2] != 6*time.Hour+30*time.Minute || raj.Shifts != 1 {
		t.Errorf("raj overnight split: %+v", raj)
	}
	if ana.Daily[0] != 2*time.Hour || ana.Total != 2*time.Hour {
		t.Errorf("ana carried-over shift: %+v", ana)
	}
	if ts.Total != 40*time.Hour+8*time.Hour+30*time.Minute+2*time.Hour {
		t.Errorf("total: %s", ts.Total)
	}

	// Push Jane over 40h: overtime is the excess.
	entries = append(entries, shift(1, "Jane Doe", at(12, 8, 0), at(12, 14, 15)))
	ts = buildTimesheet(entries, start, loc, at(13, 12, 0), OvertimeRuleFor("US"))
	jane = ts.Rows[1]
	// Friday's open shift now runs to Sunday noon: 52h, plus 6.25h Saturday.
	if want := 36*time.Hour + 52*time.Hour + 6*time.Hour + 15*time.Minute; jane.Total != want {
		t.Fatalf("jane total: %s, want %s", jane.Total, want)
	}
	if jane.Overtime != jane.Total-40*time.Hour || ts.Overtime != jane.Overtime {
		t.Errorf("overtime: row %s, sheet %s", jane.Overtime, ts.Overtime)
	}
}

func TestBuildTimesheetDST(t *testing.T) {
	loc := chicago(t)
	// US DST starts Sunday Mar 8 2026 at 02:00: that day has 23 hours.
	start := time.Date(2026, 3, 2, 0, 0, 0, 0, loc)
	in := time.Date(2026, 3, 7, 22, 0, 0, 0, loc) // Sat 22:00 CST
	out := time.Date(2026, 3, 8, 6, 0, 0, 0, loc) // Sun 06:00 CDT
	ts := buildTimesheet([]domain.TimeEntry{shift(1, "Jane", in, out)}, start, loc, out, OvertimeRuleFor("US"))
	row := ts.Rows[0]
	if row.Daily[5] != 2*time.Hour || row.Daily[6] != 5*time.Hour || row.Total != 7*time.Hour {
		t.Fatalf("DST split: %+v", row.Daily)
	}
}

func TestWeeklyTimesheetUsesRepository(t *testing.T) {
	loc := chicago(t)
	entries := newFakeEntries()
	svc := NewTimeClockService(&fakeRepo{}, entries)
	clockIn := time.Date(2026, 12, 8, 9, 0, 0, 0, loc)
	svc.now = func() time.Time { return clockIn }
	if _, err := svc.ClockIn(context.Background(), 1, 1); err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return clockIn.Add(3 * time.Hour) }
	if _, err := svc.ClockOut(context.Background(), 1, 1); err != nil {
		t.Fatal(err)
	}

	ts, err := svc.WeeklyTimesheet(context.Background(), 1, clockIn, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts.Rows) != 1 || ts.Rows[0].Daily[1] != 3*time.Hour {
		t.Fatalf("unexpected timesheet: %+v", ts.Rows)
	}
	other, _ := svc.WeeklyTimesheet(context.Background(), 1, clockIn.AddDate(0, 0, 7), loc)
	if len(other.Rows) != 0 {
		t.Fatalf("next week should be empty: %+v", other.Rows)
	}
}

func TestTimesheetFullDSTDaysAndRepeatedHour(t *testing.T) {
	loc := chicago(t)
	for _, tc := range []struct {
		month time.Month
		day   int
		hours time.Duration
	}{
		{time.March, 8, 23},
		{time.November, 1, 25},
	} {
		in := time.Date(2026, tc.month, tc.day, 0, 0, 0, 0, loc)
		out := in.AddDate(0, 0, 1)
		ts := buildTimesheet([]domain.TimeEntry{shift(1, "Jane", in, out)}, WeekStart(in, loc), loc, out, OvertimeRuleFor("US"))
		if ts.Rows[0].Daily[6] != tc.hours*time.Hour || ts.Total != tc.hours*time.Hour {
			t.Fatalf("%s: daily %s, total %s", in, ts.Rows[0].Daily[6], ts.Total)
		}
	}

	// 01:30 occurs twice in Chicago when clocks go back.
	in := time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)
	out := in.Add(time.Hour)
	if in.In(loc).Format("15:04") != out.In(loc).Format("15:04") {
		t.Fatal("fixture must span the repeated local hour")
	}
	ts := buildTimesheet([]domain.TimeEntry{shift(1, "Jane", in, out)}, WeekStart(in, loc), loc, out, OvertimeRuleFor("US"))
	if ts.Total != time.Hour {
		t.Fatalf("repeated hour duration %s", ts.Total)
	}
}

// Nepal counts overtime past 8 hours a day or 48 a week, the larger of the
// two; the United States only past 40 a week, as always (#1340).
func TestOvertimeRules(t *testing.T) {
	h := func(hours ...float64) (d [7]time.Duration) {
		for i, v := range hours {
			d[i] = time.Duration(v * float64(time.Hour))
		}
		return d
	}
	for _, tc := range []struct {
		name   string
		days   [7]time.Duration
		us, np float64
	}{
		{"six 8-hour days", h(8, 8, 8, 8, 8, 8), 8, 0},
		{"five 8-hour days", h(8, 8, 8, 8, 8), 0, 0},
		{"one long day", h(11), 0, 3},
		{"four 10-hour days", h(10, 10, 10, 10), 0, 8},
		{"seven 8-hour days", h(8, 8, 8, 8, 8, 8, 8), 16, 8},
		{"long days and a long week", h(10, 10, 10, 10, 10, 10), 20, 12},
		{"nothing", h(), 0, 0},
	} {
		if got := OvertimeRuleFor("US").Overtime(tc.days).Hours(); got != tc.us {
			t.Errorf("%s: US overtime %v, want %v", tc.name, got, tc.us)
		}
		if got := OvertimeRuleFor("NP").Overtime(tc.days).Hours(); got != tc.np {
			t.Errorf("%s: Nepal overtime %v, want %v", tc.name, got, tc.np)
		}
	}
	if got := OvertimeRuleFor("").String(); got != "over 40 hours in a week" {
		t.Errorf("US rule reads %q", got)
	}
	if got := OvertimeRuleFor("NP").String(); got != "over 8 hours in a day or 48 hours in a week" {
		t.Errorf("Nepal's rule reads %q", got)
	}
}
