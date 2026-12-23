package domain

import (
	"fmt"
	"sort"
	"time"
)

// PickupInterval is one weekly opening for pickup orders, in the store's
// local time: minutes after midnight on Weekday. A Closes at or before
// Opens runs past midnight into the next day (22:00–02:00).
type PickupInterval struct {
	Weekday time.Weekday
	Opens   int // 0–1439
	Closes  int // 1–1440
}

// Valid reports whether the interval can be saved.
func (p PickupInterval) Valid() bool {
	return p.Weekday >= time.Sunday && p.Weekday <= time.Saturday &&
		p.Opens >= 0 && p.Opens < 1440 && p.Closes > 0 && p.Closes <= 1440 && p.Opens != p.Closes
}

// PickupClosure is a whole local day with no pickup orders (a holiday).
// It closes the openings that start on that day.
type PickupClosure struct {
	Day  string // YYYY-MM-DD
	Note string
}

// PickupSchedule is everything that decides whether a store takes pickup
// orders: its weekly hours, closures, prep time, last-order cutoff and the
// merchant's pause. One rule (At) serves the storefront, cart, checkout
// and order submission (#523).
type PickupSchedule struct {
	Location *time.Location
	Hours    []PickupInterval
	Closures []PickupClosure
	// PrepMinutes is how long an order takes to get ready. CutoffMinutes
	// is how long before closing the last order is taken. Orders stop at
	// the later of the two, so nothing is promised after closing.
	PrepMinutes, CutoffMinutes int
	Paused                     bool
}

// Reasons a store is not taking pickup orders.
const (
	PickupReasonPaused  = "paused"  // the merchant paused pickup orders
	PickupReasonClosure = "closure" // closed today (holiday or other closure)
	PickupReasonClosed  = "closed"  // outside pickup hours
	PickupReasonCutoff  = "cutoff"  // open, but past the last order time
)

// PickupAvailability is the decision for one moment.
type PickupAvailability struct {
	Open bool
	// HoursSet is false for a store with no pickup hours. It still takes
	// orders (the fallback for stores that existed before hours, #523)
	// but never claims to be open now or at any time.
	HoursSet bool
	Reason   string
	Note     string // the closure's note, if any
	// Next is when orders open again, or zero when unknown (paused, or
	// no hours in the next two weeks).
	Next time.Time
	// ClosesAt ends the current opening. ReadyAbout is the earliest an
	// order placed now is ready (now plus prep time); zero without prep.
	ClosesAt, ReadyAbout time.Time
}

type pickupWindow struct{ start, end, lastOrder time.Time }

func (s PickupSchedule) loc() *time.Location {
	if s.Location == nil {
		return time.UTC
	}
	return s.Location
}

func (s PickupSchedule) closedOn(day time.Time) (bool, string) {
	key := day.Format(time.DateOnly)
	for _, c := range s.Closures {
		if c.Day == key {
			return true, c.Note
		}
	}
	return false, ""
}

// windows lists the openings that start from the day before t to two
// weeks after it, skipping closed days, in order.
func (s PickupSchedule) windows(t time.Time) []pickupWindow {
	loc := s.loc()
	lead := s.PrepMinutes
	if s.CutoffMinutes > lead {
		lead = s.CutoffMinutes
	}
	var out []pickupWindow
	for d := -1; d <= 14; d++ {
		day := time.Date(t.Year(), t.Month(), t.Day()+d, 0, 0, 0, 0, loc)
		if closed, _ := s.closedOn(day); closed {
			continue
		}
		for _, h := range s.Hours {
			if h.Weekday != day.Weekday() || !h.Valid() {
				continue
			}
			start := time.Date(day.Year(), day.Month(), day.Day(), h.Opens/60, h.Opens%60, 0, 0, loc)
			endDay := day.Day()
			if h.Closes <= h.Opens {
				endDay++
			}
			end := time.Date(day.Year(), day.Month(), endDay, h.Closes/60, h.Closes%60, 0, 0, loc)
			last := end.Add(-time.Duration(lead) * time.Minute)
			if !last.After(start) {
				continue
			}
			out = append(out, pickupWindow{start: start, end: end, lastOrder: last})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	return out
}

// At decides whether a pickup order may be placed at now.
func (s PickupSchedule) At(now time.Time) PickupAvailability {
	t := now.In(s.loc())
	a := PickupAvailability{HoursSet: len(s.Hours) > 0}
	if s.Paused {
		a.Reason = PickupReasonPaused
		return a
	}
	today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, s.loc())
	closedToday, note := s.closedOn(today)
	ready := func() {
		if s.PrepMinutes > 0 {
			a.ReadyAbout = t.Add(time.Duration(s.PrepMinutes) * time.Minute)
		}
	}
	if !a.HoursSet {
		if closedToday {
			a.Reason, a.Note = PickupReasonClosure, note
			return a
		}
		a.Open = true
		ready()
		return a
	}
	inHours := false
	ws := s.windows(t)
	for i, w := range ws {
		// An opening that runs straight into the next one (open all day,
		// or hours entered as two rows that meet at midnight) is one
		// opening: its last order time is that of the last in the run.
		// Otherwise an all-day store would refuse orders in the last
		// minutes of every day.
		end, last := w.end, w.lastOrder
		for j := i + 1; j < len(ws) && ws[j].start.Equal(end); j++ {
			end, last = ws[j].end, ws[j].lastOrder
		}
		if !t.Before(w.start) && t.Before(last) {
			a.Open, a.ClosesAt = true, end
			ready()
			return a
		}
		if !t.Before(w.start) && t.Before(w.end) {
			inHours = true
		}
		if w.start.After(t) && a.Next.IsZero() {
			a.Next = w.start
		}
	}
	switch {
	case inHours:
		a.Reason = PickupReasonCutoff
	case closedToday:
		a.Reason, a.Note = PickupReasonClosure, note
	default:
		a.Reason = PickupReasonClosed
	}
	return a
}

// Message says, for a shopper, why pickup orders are off and when they
// are next taken. It is empty when orders are open.
func (a PickupAvailability) Message(now time.Time) string {
	if a.Open {
		return ""
	}
	var why string
	switch a.Reason {
	case PickupReasonPaused:
		return "This store has paused pickup orders for now. Check back later or contact the store."
	case PickupReasonClosure:
		why = "This store is closed today"
		if a.Note != "" {
			why += " (" + a.Note + ")"
		}
		why += "."
	case PickupReasonCutoff:
		why = "This store has stopped taking pickup orders for today."
	default:
		why = "This store isn't taking pickup orders right now."
	}
	if !a.Next.IsZero() {
		why += " Pickup orders open again " + PickupWhen(a.Next, now) + "."
	}
	return why
}

// PickupWhen names a time near now for a shopper: "at 9:00 AM",
// "tomorrow at 9:00 AM" or "on Tuesday, Dec 22 at 9:00 AM", in the
// time's own zone.
func PickupWhen(at, now time.Time) string {
	now = now.In(at.Location())
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()) }
	clock := at.Format("3:04 PM")
	switch days := int(day(at).Sub(day(now)).Hours()/24 + 0.5); days {
	case 0:
		return "at " + clock
	case 1:
		return "tomorrow at " + clock
	default:
		return fmt.Sprintf("on %s at %s", at.Format("Monday, Jan 2"), clock)
	}
}

// PickupSlot is one pickup time a customer can choose: Start to End in the
// store's zone.
type PickupSlot struct{ Start, End time.Time }

// PickupSlotHorizonDays is how far ahead customers can choose a slot.
const PickupSlotHorizonDays = 7

// Slots lists the pickup times of slotMinutes that can be chosen at now:
// inside an opening, on a day that is not closed, ending by closing time,
// starting at least the prep time from now, and within the next
// PickupSlotHorizonDays days. A paused store, a store with no hours or a
// non-positive slot length has none. Capacity is the caller's concern.
func (s PickupSchedule) Slots(now time.Time, slotMinutes int) []PickupSlot {
	if s.Paused || len(s.Hours) == 0 || slotMinutes <= 0 {
		return nil
	}
	earliest := now.Add(time.Duration(s.PrepMinutes) * time.Minute)
	latest := now.AddDate(0, 0, PickupSlotHorizonDays)
	step := time.Duration(slotMinutes) * time.Minute
	var out []PickupSlot
	seen := map[int64]bool{}
	for _, w := range s.windows(now.In(s.loc())) {
		for start := w.start; !start.Add(step).After(w.end); start = start.Add(step) {
			if start.Before(earliest) || !start.Before(latest) || seen[start.Unix()] {
				continue
			}
			seen[start.Unix()] = true
			out = append(out, PickupSlot{Start: start, End: start.Add(step)})
		}
	}
	return out
}
