package domain

import (
	"strings"
	"testing"
	"time"
)

func TestPickupAvailability(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("time zone data unavailable:", err)
	}
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.ParseInLocation("2006-01-02 15:04", s, ny)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Weekdays 9:00–17:00, Friday late 18:00–02:00, closed Sunday.
	base := PickupSchedule{Location: ny, CutoffMinutes: 15, Hours: []PickupInterval{
		{time.Monday, 9 * 60, 17 * 60}, {time.Tuesday, 9 * 60, 17 * 60}, {time.Wednesday, 9 * 60, 17 * 60},
		{time.Thursday, 9 * 60, 17 * 60}, {time.Friday, 18 * 60, 2 * 60}, {time.Saturday, 10 * 60, 1440},
	}}

	lateSaturday := func(s PickupSchedule) PickupSchedule {
		s.Hours = append(append([]PickupInterval(nil), s.Hours[:5]...), PickupInterval{time.Saturday, 20 * 60, 3 * 60})
		return s
	}
	cases := []struct {
		name   string
		s      func(PickupSchedule) PickupSchedule
		now    string
		open   bool
		reason string
		next   string
	}{
		{"before opening", nil, "2026-12-14 08:59", false, PickupReasonClosed, "2026-12-14 09:00"},
		{"at opening", nil, "2026-12-14 09:00", true, "", ""},
		{"last minute before cutoff", nil, "2026-12-14 16:44", true, "", ""},
		{"at cutoff", nil, "2026-12-14 16:45", false, PickupReasonCutoff, "2026-12-15 09:00"},
		{"after closing", nil, "2026-12-14 17:00", false, PickupReasonClosed, "2026-12-15 09:00"},
		{"overnight, before midnight", nil, "2026-12-18 23:30", true, "", ""},
		{"overnight, after midnight", nil, "2026-12-19 01:30", true, "", ""},
		{"overnight, past its cutoff", nil, "2026-12-19 01:50", false, PickupReasonCutoff, "2026-12-19 10:00"},
		{"Saturday until midnight", nil, "2026-12-19 23:40", true, "", ""},
		{"Sunday, closed all day", nil, "2026-12-20 12:00", false, PickupReasonClosed, "2026-12-21 09:00"},
		{"holiday closure, with its note", func(s PickupSchedule) PickupSchedule {
			s.Closures = []PickupClosure{{Day: "2026-12-25", Note: "Christmas"}}
			return s
		}, "2026-12-25 19:00", false, PickupReasonClosure, "2026-12-26 10:00"},
		{"a closed Friday also closes its overnight hours", func(s PickupSchedule) PickupSchedule {
			s.Closures = []PickupClosure{{Day: "2026-12-25"}}
			return s
		}, "2026-12-26 01:00", false, PickupReasonClosed, "2026-12-26 10:00"},
		{"Thursday before a holiday Friday opens normally", func(s PickupSchedule) PickupSchedule {
			s.Closures = []PickupClosure{{Day: "2026-12-25"}}
			return s
		}, "2026-12-24 10:00", true, "", ""},
		{"paused overrides hours", func(s PickupSchedule) PickupSchedule { s.Paused = true; return s }, "2026-12-14 10:00", false, PickupReasonPaused, ""},
		{"prep longer than cutoff ends orders earlier", func(s PickupSchedule) PickupSchedule { s.PrepMinutes = 45; return s }, "2026-12-14 16:20", false, PickupReasonCutoff, "2026-12-15 09:00"},
		// DST starts Sunday 2026-03-08 at 2:00 (clocks jump to 3:00) and
		// ends Sunday 2026-11-01 at 2:00 (back to 1:00). Saturday runs late.
		{"overnight across the spring change", lateSaturday, "2026-03-08 01:30", true, "", ""},
		{"cutoff counts real minutes across the spring change", lateSaturday, "2026-03-08 01:50", false, PickupReasonCutoff, "2026-03-09 09:00"},
		{"overnight across the fall change", lateSaturday, "2026-11-01 02:40", true, "", ""},
		{"after the fall change closes", lateSaturday, "2026-11-01 03:00", false, PickupReasonClosed, "2026-11-02 09:00"},
	}
	for _, c := range cases {
		s := base
		if c.s != nil {
			s = c.s(base)
		}
		a := s.At(at(c.now))
		if a.Open != c.open || a.Reason != c.reason {
			t.Errorf("%s: open=%v reason=%q, want open=%v reason=%q", c.name, a.Open, a.Reason, c.open, c.reason)
		}
		if c.next != "" && !a.Next.Equal(at(c.next)) {
			t.Errorf("%s: next %v, want %s", c.name, a.Next, c.next)
		}
		if !a.Open && a.Message(at(c.now)) == "" {
			t.Errorf("%s: a closed store needs a message", c.name)
		}
	}

	if a := base.At(at("2026-12-25 19:00")); !a.Open {
		t.Error("Friday evening is open without a closure")
	}
	if a := (PickupSchedule{Location: ny, Hours: base.Hours, Closures: []PickupClosure{{Day: "2026-12-25", Note: "Christmas"}}}).At(at("2026-12-25 19:00")); !strings.Contains(a.Message(at("2026-12-25 19:00")), "(Christmas)") || !strings.Contains(a.Message(at("2026-12-25 19:00")), "tomorrow at 10:00 AM") {
		t.Errorf("closure message: %q", a.Message(at("2026-12-25 19:00")))
	}

	// No hours: orders still taken, but nothing claims "open".
	none := PickupSchedule{Location: ny, PrepMinutes: 20}
	if a := none.At(at("2026-12-20 03:00")); !a.Open || a.HoursSet || !a.ClosesAt.IsZero() || !a.ReadyAbout.Equal(at("2026-12-20 03:20")) {
		t.Errorf("no hours: %+v", a)
	}
	none.Closures = []PickupClosure{{Day: "2026-12-20"}}
	if a := none.At(at("2026-12-20 03:00")); a.Open || a.Reason != PickupReasonClosure {
		t.Errorf("no hours, closed today: %+v", a)
	}
	none.Closures, none.Paused = nil, true
	if a := none.At(at("2026-12-20 03:00")); a.Open || a.Reason != PickupReasonPaused || !a.Next.IsZero() {
		t.Errorf("no hours, paused: %+v", a)
	}

	for _, p := range []PickupInterval{{time.Monday, 600, 600}, {time.Monday, -1, 60}, {time.Monday, 0, 1441}, {7, 0, 60}} {
		if p.Valid() {
			t.Errorf("%+v should be invalid", p)
		}
	}
}

func TestPickupWhen(t *testing.T) {
	now := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	for at, want := range map[time.Time]string{
		time.Date(2026, 12, 14, 21, 30, 0, 0, time.UTC): "at 9:30 PM",
		time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC):   "tomorrow at 9:00 AM",
		time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC):   "on Thursday, Dec 17 at 9:00 AM",
	} {
		if got := PickupWhen(at, now); got != want {
			t.Errorf("%v: %q, want %q", at, got, want)
		}
	}
}

// An all-day store, or hours that meet at midnight, is one opening: the
// last minutes of a day are not a cutoff when the next day is open too.
func TestPickupAvailabilityAcrossMidnight(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("time zone data unavailable:", err)
	}
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.ParseInLocation("2006-01-02 15:04", s, ny)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	var allDay []PickupInterval
	for d := time.Sunday; d <= time.Saturday; d++ {
		allDay = append(allDay, PickupInterval{d, 0, 1440})
	}
	open := PickupSchedule{Location: ny, PrepMinutes: 20, Hours: allDay}
	// 17 Dec 2026 is a Thursday; 23:50 is inside the last 20 minutes of it.
	if a := open.At(at("2026-12-17 23:50")); !a.Open || !a.ReadyAbout.Equal(at("2026-12-18 00:10")) {
		t.Errorf("all day, ten minutes before midnight: %+v", a)
	}
	// Closed tomorrow: the cutoff before midnight applies.
	open.Closures = []PickupClosure{{Day: "2026-12-18"}}
	if a := open.At(at("2026-12-17 23:50")); a.Open || a.Reason != PickupReasonCutoff {
		t.Errorf("all day, closed tomorrow: %+v", a)
	}
	// No hours tomorrow: the same.
	thursdayOnly := PickupSchedule{Location: ny, PrepMinutes: 20, Hours: []PickupInterval{{time.Thursday, 0, 1440}}}
	if a := thursdayOnly.At(at("2026-12-17 23:50")); a.Open || a.Reason != PickupReasonCutoff {
		t.Errorf("Thursday only, past the cutoff: %+v", a)
	}
	if a := thursdayOnly.At(at("2026-12-17 23:30")); !a.Open || !a.ClosesAt.Equal(at("2026-12-18 00:00")) {
		t.Errorf("Thursday only, before the cutoff: %+v", a)
	}
}
