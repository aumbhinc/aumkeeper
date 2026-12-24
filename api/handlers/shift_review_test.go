package handlers

import (
	"testing"
	"time"
)

// Clocks go back at 2 AM on 1 November 2026 in Chicago, so 1:30 AM happens
// twice (#1512). -5 is before the change, -6 after it.
func TestMatchPunchWhenClocksGoBack(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for name, tt := range map[string]struct{ form, stored, want string }{
		"untouched, second 1:30":           {"2026-11-01T01:30", "2026-11-01T01:30:42-06:00", "2026-11-01T01:30:42-06:00"},
		"untouched, first 1:30":            {"2026-11-01T01:30", "2026-11-01T01:30:42-05:00", "2026-11-01T01:30:42-05:00"},
		"changed, stays after the change":  {"2026-11-01T01:40", "2026-11-01T01:30:00-06:00", "2026-11-01T01:40:00-06:00"},
		"changed, stays before the change": {"2026-11-01T01:40", "2026-11-01T01:30:00-05:00", "2026-11-01T01:40:00-05:00"},
		"moved to an hour that is unique":  {"2026-11-01T03:00", "2026-11-01T01:30:00-05:00", "2026-11-01T03:00:00-06:00"},
		"moved back over the change":       {"2026-10-31T23:00", "2026-11-01T01:30:00-06:00", "2026-10-31T23:00:00-05:00"},
		// Which 1:30 was meant can't be known from the form: read as before.
		"clock-out 9 AM moved into the hour": {"2026-11-01T01:30", "2026-11-01T09:00:00-06:00", "2026-11-01T01:30:00-05:00"},
		"clock-in 3 AM moved into the hour":  {"2026-11-01T01:30", "2026-11-01T03:00:00-06:00", "2026-11-01T01:30:00-05:00"},
		"ordinary day":                       {"2026-12-08T17:30", "2026-12-08T17:00:09-06:00", "2026-12-08T17:30:00-06:00"},
		"summer time replaces winter time":   {"2026-07-01T09:00", "2026-12-08T17:00:00-06:00", "2026-07-01T09:00:00-05:00"},
	} {
		in, _, err := parseShiftTimes(tt.form, "", loc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := matchPunch(in, at(tt.stored), loc); !got.Equal(at(tt.want)) {
			t.Errorf("%s: got %s, want %s", name, got.In(loc).Format(time.RFC3339), tt.want)
		}
	}
}

// A forgotten clock-out has no stored punch to go by, only the clock-in.
func TestMatchClockOutOfOpenShift(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct{ in, form, want string }{
		"in and out in the second 1 AM hour": {"2026-11-01T01:40:00-06:00", "2026-11-01T01:55", "2026-11-01T01:55:00-06:00"},
		"in the first hour, out the second":  {"2026-11-01T01:40:00-05:00", "2026-11-01T01:30", "2026-11-01T01:30:00-06:00"},
		"out before in stays wrong":          {"2026-11-01T05:00:00-06:00", "2026-11-01T04:00", "2026-11-01T04:00:00-06:00"},
		"ordinary clock-out":                 {"2026-12-08T09:00:00-06:00", "2026-12-08T17:30", "2026-12-08T17:30:00-06:00"},
	} {
		in, err := time.Parse(time.RFC3339, tt.in)
		if err != nil {
			t.Fatal(err)
		}
		_, out, err := parseShiftTimes("2026-11-01T00:00", tt.form, loc)
		if err != nil {
			t.Fatal(err)
		}
		if got := matchClockOut(in, *out, nil, loc).Format(time.RFC3339); got != tt.want {
			t.Errorf("%s: got %s, want %s", name, got, tt.want)
		}
	}
}
