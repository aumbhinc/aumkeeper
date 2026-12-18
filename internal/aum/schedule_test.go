package aum

import (
	"errors"
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func mustNext(t *testing.T, r Recurrence, after time.Time, loc *time.Location) time.Time {
	t.Helper()
	next, err := r.Next(after, loc)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestScheduleNextDaily(t *testing.T) {
	chicago := mustLoc(t, "America/Chicago")
	daily := Recurrence{Frequency: FrequencyDaily, At: "07:30"}
	for _, c := range []struct{ after, want string }{
		// Before the time today: today. CST is UTC-6.
		{"2026-12-17T12:00:00Z", "2026-12-17T13:30:00Z"},
		// Exactly at the time: strictly after, so tomorrow.
		{"2026-12-17T13:30:00Z", "2026-12-18T13:30:00Z"},
		{"2026-12-17T20:00:00Z", "2026-12-18T13:30:00Z"},
		// Late evening local is already the next UTC day.
		{"2026-12-18T05:00:00Z", "2026-12-18T13:30:00Z"},
		// Across the year end.
		{"2026-12-31T20:00:00Z", "2027-01-01T13:30:00Z"},
	} {
		if got := mustNext(t, daily, utc(c.after), chicago); !got.Equal(utc(c.want)) {
			t.Errorf("after %s: next %s, want %s", c.after, got.UTC().Format(time.RFC3339), c.want)
		}
	}
	// A zone with a half-hour offset and no clock changes.
	kolkata := mustLoc(t, "Asia/Kolkata")
	if got := mustNext(t, daily, utc("2026-12-17T00:00:00Z"), kolkata); !got.Equal(utc("2026-12-17T02:00:00Z")) {
		t.Errorf("Kolkata: %s", got.UTC())
	}
}

func TestScheduleNextWeekly(t *testing.T) {
	chicago := mustLoc(t, "America/Chicago")
	// Mondays and Thursdays at 09:00. 17 December 2026 is a Thursday.
	weekly := Recurrence{Frequency: FrequencyWeekly, Weekdays: []time.Weekday{time.Thursday, time.Monday}, At: "09:00"}
	for _, c := range []struct{ after, want string }{
		{"2026-12-17T14:00:00Z", "2026-12-17T15:00:00Z"}, // Thursday 08:00: today
		{"2026-12-17T16:00:00Z", "2026-12-21T15:00:00Z"}, // Thursday 10:00: Monday
		{"2026-12-21T15:00:00Z", "2026-12-24T15:00:00Z"}, // Monday 09:00: Thursday
		{"2026-12-24T15:00:01Z", "2026-12-28T15:00:00Z"},
	} {
		got := mustNext(t, weekly, utc(c.after), chicago)
		if !got.Equal(utc(c.want)) {
			t.Errorf("after %s: next %s, want %s", c.after, got.UTC().Format(time.RFC3339), c.want)
		}
		if d := got.In(chicago).Weekday(); d != time.Monday && d != time.Thursday {
			t.Errorf("after %s: runs on %s", c.after, d)
		}
	}
	// One day a week, asked right after it ran: a full week later.
	sunday := Recurrence{Frequency: FrequencyWeekly, Weekdays: []time.Weekday{time.Sunday}, At: "18:00"}
	if got := mustNext(t, sunday, utc("2026-12-21T00:00:00Z"), chicago); !got.Equal(utc("2026-12-28T00:00:00Z")) {
		t.Errorf("weekly Sunday: %s", got.UTC())
	}
}

// Clocks in Chicago go forward at 02:00 on 8 March 2026 and back at 02:00
// on 1 November 2026.
func TestScheduleNextAcrossDaylightSaving(t *testing.T) {
	chicago := mustLoc(t, "America/Chicago")

	// A time that keeps existing keeps its wall-clock time: 07:30 local is
	// 13:30 UTC before the change and 12:30 UTC after it.
	morning := Recurrence{Frequency: FrequencyDaily, At: "07:30"}
	if got := mustNext(t, morning, utc("2026-03-07T13:30:00Z"), chicago); !got.Equal(utc("2026-03-08T12:30:00Z")) {
		t.Errorf("07:30 on the spring change: %s", got.UTC())
	}
	if got := mustNext(t, morning, utc("2026-10-31T12:30:00Z"), chicago); !got.Equal(utc("2026-11-01T13:30:00Z")) {
		t.Errorf("07:30 on the autumn change: %s", got.UTC())
	}

	// 02:30 does not exist on 8 March: it runs an hour later, at 03:30 CDT,
	// once, and is back at 02:30 the next day.
	gap := Recurrence{Frequency: FrequencyDaily, At: "02:30"}
	first := mustNext(t, gap, utc("2026-03-07T12:00:00Z"), chicago)
	if !first.Equal(utc("2026-03-08T08:30:00Z")) {
		t.Fatalf("02:30 in the gap: %s", first.UTC())
	}
	if h, m, _ := first.In(chicago).Clock(); h != 3 || m != 30 {
		t.Errorf("02:30 in the gap ran at %02d:%02d local", h, m)
	}
	second := mustNext(t, gap, first, chicago)
	if !second.Equal(utc("2026-03-09T07:30:00Z")) {
		t.Errorf("the day after the gap: %s", second.UTC())
	}

	// 01:30 happens twice on 1 November: it runs at the first (CDT) only.
	repeat := Recurrence{Frequency: FrequencyDaily, At: "01:30"}
	first = mustNext(t, repeat, utc("2026-10-31T12:00:00Z"), chicago)
	if !first.Equal(utc("2026-11-01T06:30:00Z")) {
		t.Fatalf("01:30 repeated: %s", first.UTC())
	}
	second = mustNext(t, repeat, first, chicago)
	if !second.Equal(utc("2026-11-02T07:30:00Z")) {
		t.Errorf("after the first 01:30 the next run is %s, want the next day (not the repeated hour)", second.UTC())
	}
	// Asked during the repeated hour, after the first 01:30 has passed.
	if got := mustNext(t, repeat, utc("2026-11-01T07:10:00Z"), chicago); !got.Equal(utc("2026-11-02T07:30:00Z")) {
		t.Errorf("asked in the repeated hour: %s", got.UTC())
	}

	// Walking a month across each change gives exactly one run a day.
	for _, start := range []string{"2026-02-25T00:00:00Z", "2026-10-20T00:00:00Z"} {
		for _, at := range []string{"00:00", "01:30", "02:00", "02:30", "03:00", "23:59"} {
			r := Recurrence{Frequency: FrequencyDaily, At: at}
			cur := utc(start)
			var lastDay time.Time
			for i := 0; i < 30; i++ {
				next := mustNext(t, r, cur, chicago)
				if !next.After(cur) {
					t.Fatalf("%s from %s: %s is not after %s", at, start, next, cur)
				}
				y, m, d := next.In(chicago).Date()
				day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
				if !lastDay.IsZero() && !day.Equal(lastDay.AddDate(0, 0, 1)) {
					t.Fatalf("%s from %s: ran %s after %s", at, start, day.Format(time.DateOnly), lastDay.Format(time.DateOnly))
				}
				lastDay, cur = day, next
			}
		}
	}
}

func TestScheduleRecurrenceValidation(t *testing.T) {
	for _, r := range []Recurrence{
		{Frequency: FrequencyDaily, At: "7:30"},
		{Frequency: FrequencyDaily, At: "24:00"},
		{Frequency: FrequencyDaily, At: "12:60"},
		{Frequency: FrequencyDaily, At: ""},
		{Frequency: FrequencyDaily, At: "12:00", Weekdays: []time.Weekday{time.Monday}},
		{Frequency: FrequencyWeekly, At: "12:00"},
		{Frequency: FrequencyWeekly, At: "12:00", Weekdays: []time.Weekday{7}},
		{Frequency: FrequencyWeekly, At: "12:00", Weekdays: []time.Weekday{-1}},
		{Frequency: "monthly", At: "12:00"},
	} {
		_, err := r.Next(time.Now(), time.UTC)
		var pe *PlanError
		if !errors.As(err, &pe) {
			t.Errorf("%+v: err %v, want a plan error", r, err)
		}
	}
	// A stored rule reads back as the recurrence it came from.
	r := Recurrence{Frequency: FrequencyWeekly, Weekdays: []time.Weekday{time.Saturday, time.Monday, time.Monday}, At: "06:05"}
	ru, err := r.parse()
	if err != nil {
		t.Fatal(err)
	}
	back := ru.recurrence()
	if back.Frequency != FrequencyWeekly || back.At != "06:05" || len(back.Weekdays) != 2 ||
		back.Weekdays[0] != time.Monday || back.Weekdays[1] != time.Saturday {
		t.Errorf("round trip: %+v", back)
	}
}
