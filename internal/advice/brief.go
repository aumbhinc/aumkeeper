package advice

import (
	"fmt"
	"math"
	"time"
)

// Span is a length of time the owner's brief covers.
type Span string

const (
	Day   Span = "day"
	Week  Span = "week"
	Month Span = "month" // four whole weeks, so weekdays match
)

// Totals are one period's figures for the brief.
type Totals struct {
	Period
	RefundCents    int64
	CollectedCents int64
	StaffMinutes   int64
	// Traded is set when the whole period had a sale, also after the time
	// of day a running day is cut off at.
	Traded bool
	// OpenCents are orders placed and not handed over yet. They are part of
	// the brief's sales, for the period and for what it is set against,
	// because an earlier period's orders have since been handed over.
	OpenCents int64
	// LongShifts were left out of StaffMinutes: over 16 hours is a
	// forgotten clock-out.
	LongShifts int
	// Whole is set when the business was already selling when the period began.
	Whole bool
}

// Change is one line of the brief: a figure against what is usual.
type Change struct {
	Label, Now, Usual string
	// State is "better", "worse", "steady", or "" when there is nothing
	// fair to compare with. Note says why when it is this figure's own
	// reason; NoComparison is the reason for a whole brief.
	State, Note string
}

// Tomorrow is what the records already know about the next day.
type Tomorrow struct {
	Date          time.Time
	Deliveries    int // purchase orders expected that day
	TasksDue      int
	InvoicesDue   int
	InvoicesCents int64
	PickupsOpen   int // online orders still to get ready
	ShiftsPlanned int
	UsesSchedule  bool  // shifts were planned in the last four weeks
	UsualCents    int64 // average sales on that weekday
	UsualDays     int   // how many of the last four had sales
}

const (
	paymentsLabel = "Payments received"
	hoursLabel    = "Hours worked"
)

// minUsualDays is how many of the last four same weekdays need sales
// before a day is compared with them.
const minUsualDays = 3

// CompareDay sets a day so far against the same weekday of the last four
// weeks, each cut off at the same time of day. A difference is called one
// only when it is at least a tenth and outside everything those days did.
func CompareDay(now Totals, before []Totals, money func(int64) string, scale int64) []Change {
	var usable []Totals
	for _, t := range before {
		if t.Traded {
			usable = append(usable, t)
		}
	}
	out := compare(now, usable, len(usable) >= minUsualDays, money, scale)
	noteOpen(out, now, money)
	for i := range out {
		if out[i].Label == paymentsLabel && out[i].Usual != "" {
			// Payments carry a date but no time, so a day still running
			// can't fairly be set against whole ones.
			out[i].Usual, out[i].Note = "", "Shown for the whole day so far. Earlier days can't be cut off at this time."
		}
	}
	return out
}

// ComparePeriods sets a whole period against the one before it.
func ComparePeriods(now, before Totals, money func(int64) string, scale int64) []Change {
	out := compare(now, []Totals{before}, before.Traded && before.Whole, money, scale)
	noteOpen(out, now, money)
	return out
}

// noteOpen says on the sales line how much of it isn't handed over yet.
func noteOpen(cs []Change, now Totals, money func(int64) string) {
	if now.OpenCents != 0 {
		cs[0].Note = "Includes " + money(now.OpenCents) + " ordered and not handed over yet."
	}
}

// NoComparison is why nothing in cs has an earlier figure, or "" when
// something does.
func NoComparison(cs []Change, span Span) string {
	for _, c := range cs {
		if c.Usual != "" {
			return ""
		}
	}
	if span == Day {
		return fmt.Sprintf("There is no comparison yet: at least %d of the last 4 same weekdays need sales first.", minUsualDays)
	}
	return "There is no comparison yet: it needs a whole earlier period with sales."
}

func compare(now Totals, before []Totals, enough bool, money func(int64) string, scale int64) []Change {
	count := func(n int64) string { return fmt.Sprint(n) }
	line := func(label string, more bool, least int64, show func(int64) string, of func(Totals) (int64, bool)) Change {
		c := Change{Label: label}
		v, ok := of(now)
		if !ok {
			c.Now, c.Note = "Unknown", "Some sales have no cost on file."
			return c
		}
		c.Now = show(v)
		if !enough {
			return c
		}
		lo, hi, sum := int64(math.MaxInt64), int64(math.MinInt64), int64(0)
		for _, t := range before {
			b, ok := of(t)
			if !ok {
				c.Note = "Earlier sales have no cost on file, so it can't be compared."
				return c
			}
			lo, hi, sum = min(lo, b), max(hi, b), sum+b
		}
		usual := int64(math.Round(float64(sum) / float64(len(before))))
		c.Usual, c.State = show(usual), "steady"
		diff := v - usual
		size := max(diff, -diff)
		if size < least || float64(size) < 0.1*math.Abs(float64(usual)) || (v >= lo && v <= hi) {
			return c
		}
		if (diff > 0) == more {
			c.State = "better"
		} else {
			c.State = "worse"
		}
		return c
	}
	out := []Change{
		line("Sales, without tax", true, 1000*max(scale, 1), money, func(t Totals) (int64, bool) { return t.NetCents, true }),
		line("Number of sales", true, 2, count, func(t Totals) (int64, bool) { return t.Orders, true }),
		line("Gross profit", true, 1000*max(scale, 1), money, func(t Totals) (int64, bool) { return t.Gross() }),
		line("Discounts given", false, 1000*max(scale, 1), money, func(t Totals) (int64, bool) { return t.DiscountCents, true }),
		line("Refunds", false, 1000*max(scale, 1), money, func(t Totals) (int64, bool) { return t.RefundCents, true }),
	}
	// Money received and hours worked are facts, not good or bad news.
	for _, c := range []Change{
		line(paymentsLabel, true, 1000*max(scale, 1), money, func(t Totals) (int64, bool) { return t.CollectedCents, true }),
		line(hoursLabel, true, 60, func(m int64) string { return fmt.Sprintf("%.1f", float64(m)/60) }, func(t Totals) (int64, bool) { return t.StaffMinutes, true }),
	} {
		c.State = ""
		if c.Label == hoursLabel && now.LongShifts > 0 {
			c.Note = "Leaves out shifts of more than 16 hours, which look like a forgotten clock-out."
		}
		out = append(out, c)
	}
	return out
}

// Step is one thing to do tomorrow, with where to do it.
type Step struct{ Text, URL, Link string }

// NextSteps turns tomorrow's records and the most urgent items into a
// short list. It never adds a step that no record supports.
func NextSteps(t Tomorrow, items []Item, money func(int64) string) []Step {
	var out []Step
	add := func(text, url, link string) { out = append(out, Step{text, url, link}) }
	day := t.Date.Format("Monday")
	many := func(n int, one, more string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, more)
	}
	if t.UsesSchedule && t.ShiftsPlanned == 0 && t.UsualDays >= minUsualDays {
		add(fmt.Sprintf("Nobody is on the schedule for %s. You usually sell about %s that day.", day, money(t.UsualCents)), "/schedule", "Plan the day")
	}
	if t.PickupsOpen > 0 {
		add(fmt.Sprintf("Get %s ready.", many(t.PickupsOpen, "online order", "online orders")), "/orders", "Open orders")
	}
	if t.Deliveries > 0 {
		add(fmt.Sprintf("Have someone ready to receive %s, and record what arrives.", many(t.Deliveries, "delivery", "deliveries")), "/purchasing", "Open purchasing")
	}
	n := 0
	for _, it := range items {
		if n == 3 || it.Urgency == Plan {
			break
		}
		add(it.Title+". "+it.Do, it.URL, it.Link)
		n++
	}
	if t.InvoicesDue > 0 {
		add(fmt.Sprintf("Expect payment: %s due, worth %s.", many(t.InvoicesDue, "invoice is", "invoices are"), money(t.InvoicesCents)), "/invoices", "Open invoices")
	}
	if t.TasksDue > 0 {
		add(fmt.Sprintf("Finish %s due that day.", many(t.TasksDue, "task", "tasks")), "/tasks", "Open tasks")
	}
	return out
}
