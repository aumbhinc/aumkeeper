package domain

import (
	"testing"
	"time"
)

func slotStarts(slots []PickupSlot, loc *time.Location) []string {
	var out []string
	for _, s := range slots {
		out = append(out, s.Start.In(loc).Format("Mon 15:04"))
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Slots are future, inside the opening, in the store's zone, and past ones
// are hidden (#531).
func TestPickupSlots(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip("time zone data unavailable")
	}
	s := PickupSchedule{Location: la, Hours: []PickupInterval{{Weekday: time.Monday, Opens: 9 * 60, Closes: 10 * 60}}}

	// 08:50 Monday in Los Angeles is 16:50 UTC. Both slots are offered, and
	// they are Monday 09:00 and 09:30 store time (17:00 and 17:30 UTC).
	now := time.Date(2026, 12, 21, 16, 50, 0, 0, time.UTC)
	got := s.Slots(now, 30)
	if want := []string{"Mon 09:00", "Mon 09:30"}; !equalStrings(slotStarts(got, la), want) {
		t.Fatalf("slots = %v, want %v", slotStarts(got, la), want)
	}
	if got[0].Start.UTC().Hour() != 17 {
		t.Errorf("first slot at %v UTC, want 17:00", got[0].Start.UTC())
	}

	// Past slots are hidden: at 09:10 the 09:00 slot is gone.
	now = time.Date(2026, 12, 21, 17, 10, 0, 0, time.UTC)
	if first := s.Slots(now, 30)[0]; first.Start.In(la).Format("Mon 15:04") != "Mon 09:30" {
		t.Errorf("first slot at 09:10 = %v, want Mon 09:30", first.Start.In(la))
	}
	// At 09:31 the 09:30 slot has started and is hidden; the next open day
	// is the following Monday. A slot starting exactly now is still offered.
	if first := s.Slots(time.Date(2026, 12, 21, 17, 30, 0, 0, time.UTC), 30)[0]; first.Start.In(la).Format("15:04") != "09:30" {
		t.Errorf("first slot at 09:30 sharp = %v, want 09:30", first.Start.In(la))
	}
	now = time.Date(2026, 12, 21, 17, 31, 0, 0, time.UTC)
	if first := s.Slots(now, 30)[0]; first.Start.In(la).Day() != 28 {
		t.Errorf("first slot at 09:30 = %v, want the following Monday", first.Start.In(la))
	}

	// Just before midnight Sunday in Los Angeles it is already Monday in
	// UTC. The store's day decides: Monday 09:00 local is still the first slot.
	now = time.Date(2026, 12, 21, 7, 50, 0, 0, time.UTC) // Sunday 23:50 PST
	if first := s.Slots(now, 30)[0]; first.Start.In(la).Format("Mon 15:04") != "Mon 09:00" || first.Start.In(la).Day() != 21 {
		t.Errorf("first slot = %v, want Monday 21st 09:00 local", first.Start.In(la))
	}

	// Slots end by closing time: a 45 minute slot fits once in an hour.
	one := s.Slots(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), 45)
	if len(one) != 1 || one[0].End.Sub(one[0].Start) != 45*time.Minute {
		t.Errorf("bad 45 minute slot: %+v", one)
	}
}

func TestPickupSlotsRules(t *testing.T) {
	loc := time.UTC
	hours := []PickupInterval{{Weekday: time.Monday, Opens: 9 * 60, Closes: 11 * 60}}
	monday8 := time.Date(2026, 12, 21, 8, 0, 0, 0, loc)

	// Paused, no hours and a zero length offer nothing.
	if n := len((PickupSchedule{Location: loc, Hours: hours, Paused: true}).Slots(monday8, 30)); n != 0 {
		t.Errorf("paused: %d slots", n)
	}
	if n := len((PickupSchedule{Location: loc}).Slots(monday8, 30)); n != 0 {
		t.Errorf("no hours: %d slots", n)
	}
	if n := len((PickupSchedule{Location: loc, Hours: hours}).Slots(monday8, 0)); n != 0 {
		t.Errorf("zero length: %d slots", n)
	}

	// A closed day offers nothing that day; prep time pushes the first slot.
	both := append([]PickupInterval{{Weekday: time.Tuesday, Opens: 9 * 60, Closes: 11 * 60}}, hours...)
	closed := PickupSchedule{Location: loc, Hours: both, Closures: []PickupClosure{{Day: "2026-12-21"}}}
	if first := closed.Slots(monday8, 30)[0]; first.Start.Day() != 22 {
		t.Errorf("closed Monday: first slot %v, want Tuesday the 22nd", first.Start)
	}
	prep := PickupSchedule{Location: loc, Hours: hours, PrepMinutes: 45}
	if first := prep.Slots(monday8.Add(30*time.Minute), 30)[0]; first.Start.Format("15:04") != "09:30" {
		t.Errorf("prep 45 at 08:30: first slot %v, want 09:30", first.Start)
	}

	// Nothing is offered beyond the horizon.
	for _, sl := range (PickupSchedule{Location: loc, Hours: hours}).Slots(monday8, 30) {
		if !sl.Start.Before(monday8.AddDate(0, 0, PickupSlotHorizonDays)) {
			t.Errorf("slot %v is past the horizon", sl.Start)
		}
	}

	// An opening that runs past midnight keeps its slots after midnight.
	night := PickupSchedule{Location: loc, Hours: []PickupInterval{{Weekday: time.Monday, Opens: 22 * 60, Closes: 120}}}
	got := night.Slots(time.Date(2026, 12, 21, 21, 0, 0, 0, loc), 60)
	if len(got) != 4 || got[3].Start.Format("Mon 15:04") != "Tue 01:00" {
		t.Errorf("overnight slots = %v", slotStarts(got, loc))
	}
}

// Across the spring-forward night the wall clock skips 02:00-03:00 but the
// slots stay on real time and inside the opening.
func TestPickupSlotsDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("time zone data unavailable")
	}
	// Saturday 2027-03-13 22:00 to 04:00, over the 2027-03-14 change.
	s := PickupSchedule{Location: ny, Hours: []PickupInterval{{Weekday: time.Saturday, Opens: 22 * 60, Closes: 4 * 60}}}
	got := s.Slots(time.Date(2027, 3, 13, 12, 0, 0, 0, ny), 60)
	// 22:00 to 04:00 is five real hours that night.
	if len(got) != 5 {
		t.Fatalf("slots over the DST night = %v, want 5", slotStarts(got, ny))
	}
	for i := 1; i < len(got); i++ {
		if got[i].Start.Sub(got[i-1].Start) != time.Hour {
			t.Errorf("slots %d and %d are %v apart", i-1, i, got[i].Start.Sub(got[i-1].Start))
		}
	}
}
