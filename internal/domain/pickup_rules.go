package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// PickupRules are the store owner's rules for online pickup orders (#1556):
// how long an order waits to be accepted, whether a booked time holds it
// longer, and how long a ready order is kept.
type PickupRules struct {
	// AcceptHours is how long an order may wait for the store to accept it.
	AcceptHours int
	// HoldBooked keeps an order booked for a pickup time until that time
	// has ended, even when AcceptHours have passed.
	HoldBooked bool
	// CollectDays is how long a ready order is kept for the customer before
	// it is cancelled and its stock returns. 0 keeps it until staff act.
	CollectDays int
	// Note is the store's own words about changes and cancellations.
	Note string
}

// Limits on what an owner can choose.
const (
	MaxAcceptHours    = 168 // a week, as far ahead as a time can be booked
	MaxCollectDays    = 60  // as long as the customer's order link works
	MaxPickupRuleNote = 300
)

// DefaultPickupRules apply until the owner changes them. Releasing ready
// orders is off until the owner chooses it, because it cancels real orders.
func DefaultPickupRules() PickupRules {
	return PickupRules{AcceptHours: 48, HoldBooked: true, CollectDays: 0}
}

// ErrPickupRules means a rule is outside its limits.
var ErrPickupRules = errors.New("invalid pickup rules")

// Clean trims the note and checks every rule.
func (p PickupRules) Clean() (PickupRules, error) {
	p.Note = strings.TrimSpace(strings.ReplaceAll(p.Note, "\r\n", "\n"))
	if p.AcceptHours < 1 || p.AcceptHours > MaxAcceptHours || p.CollectDays < 0 || p.CollectDays > MaxCollectDays ||
		!utf8.ValidString(p.Note) || utf8.RuneCountInString(p.Note) > MaxPickupRuleNote {
		return p, ErrPickupRules
	}
	for _, r := range p.Note {
		if unicode.IsControl(r) && r != '\n' {
			return p, ErrPickupRules
		}
	}
	return p, nil
}

// Hours writes AcceptHours for people: "1 hour", "36 hours", "2 days".
func (p PickupRules) Hours() string {
	if p.AcceptHours >= 48 && p.AcceptHours%24 == 0 {
		return plural(p.AcceptHours/24, "day")
	}
	return plural(p.AcceptHours, "hour")
}

// Days writes CollectDays for people: "1 day", "7 days".
func (p PickupRules) Days() string { return plural(p.CollectDays, "day") }

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// AcceptBy is when an order placed at placed is cancelled if the store has
// not accepted it. slotEnd is the end of its booked time, or zero.
func (p PickupRules) AcceptBy(placed, slotEnd time.Time) time.Time {
	by := placed.Add(time.Duration(p.AcceptHours) * time.Hour)
	if p.HoldBooked && slotEnd.After(by) {
		by = slotEnd
	}
	return by
}

// PickupReminderNotice is how long before a ready order is released its
// customer is reminded, at the least.
const PickupReminderNotice = 24 * time.Hour

// CollectBy is when a ready order is released: CollectDays after it was
// ready, or after its booked time when that is later, and never sooner than
// a day after the mail server took the customer's reminder. Zero when never.
func (p PickupRules) CollectBy(ready, slotEnd, reminded time.Time) time.Time {
	if p.CollectDays == 0 || ready.IsZero() {
		return time.Time{}
	}
	if slotEnd.After(ready) {
		ready = slotEnd
	}
	by := ready.Add(time.Duration(p.CollectDays) * 24 * time.Hour)
	if !reminded.IsZero() && reminded.Add(PickupReminderNotice).After(by) {
		by = reminded.Add(PickupReminderNotice)
	}
	return by
}
