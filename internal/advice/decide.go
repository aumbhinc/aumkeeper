package advice

import "time"

// Statuses an owner can give a recommendation (#1472).
const (
	Approved  = "approved"
	Rejected  = "rejected"
	Postponed = "postponed"
)

// AskAgainDays is how long an answered recommendation stays quiet. After an
// approval it is the time the result is measured over, and a day.
var AskAgainDays = map[string]int{Approved: WindowDays + 1, Rejected: WindowDays, Postponed: 7}

// Measures an outcome can have.
const (
	MeasureGross   = "gross"   // the product's gross profit over four weeks
	MeasureStock   = "stock"   // the money in the product's stock, at cost
	MeasureOverdue = "overdue" // what the customer owes past due
)

// Baseline is the figure to look at again later for it, as it is now. ok is
// false when the records can't give one.
func Baseline(f *Facts, it Item) (measure string, cents int64, ok bool) {
	switch it.Kind {
	case "sold-below-cost", "priced-below-cost", "thin-margin", "cost-rose", "sales-fell", "many-returns",
		"sold-out", "reorder", "cheaper-supplier":
		measure = MeasureGross
	case "too-much-stock", "not-selling":
		measure = MeasureStock
	case "overdue":
		for _, d := range f.Debtors {
			if d.ID == it.Ref {
				return MeasureOverdue, d.OverdueCents, true
			}
		}
		return "", 0, false
	default:
		return "", 0, false
	}
	for i := range f.Products {
		p := &f.Products[i]
		if p.ID != it.Ref {
			continue
		}
		if measure == MeasureStock {
			return measure, p.Stock * p.CostCents, p.CostCents > 0
		}
		return measure, p.Recent.NetCents - p.Recent.CostCents, p.Recent.CostKnown
	}
	return "", 0, false
}

// Decision is what an owner decided about one recommendation.
type Decision struct {
	Kind, Title, Status  string
	Period               string
	Urgency              Urgency
	Ref                  int
	DecidedOn, AskAgain  time.Time
	WorthCents, Baseline int64
	Measure              string // "" when nothing is measured
	// After is the figure now, known only when AfterKnown.
	After      int64
	AfterKnown bool
}

// Same reports whether d answered the same question as it.
func (d Decision) Same(it Item) bool {
	return d.Kind == it.Kind && d.Ref == it.Ref && d.Period == it.Period
}

// Worse reports whether it has become a different matter since somebody saw
// it at this urgency and worth: more urgent, or half as much again and by
// at least a small amount.
func Worse(it Item, urgency Urgency, worthCents, scale int64) bool {
	return it.Urgency < urgency || it.BenefitCents >= worthCents+max(worthCents/2, minValueCents*max(scale, 1))
}

// Hides reports whether d still answers it on today.
func (d Decision) Hides(it Item, today time.Time, scale int64) bool {
	return d.Same(it) && today.Before(d.AskAgain) && !Worse(it, d.Urgency, d.WorthCents, scale)
}

// Open leaves out what the owner has already answered. ds is newest first,
// and only the newest answer to a question counts.
func Open(items []Item, ds []Decision, today time.Time, scale int64) []Item {
	var out []Item
	for _, it := range items {
		answered := false
		for _, d := range ds {
			if d.Same(it) {
				answered = d.Hides(it, today, scale)
				break
			}
		}
		if !answered {
			out = append(out, it)
		}
	}
	return out
}

// Outcome says what the records show since an approval. It never says that
// the decision caused it.
func (d Decision) Outcome(today time.Time, money func(int64) string) string {
	if d.Status != Approved || d.Measure == "" {
		return ""
	}
	passed := int(today.Sub(d.DecidedOn).Hours()/24) - 1 // whole days since
	switch d.Measure {
	case MeasureGross:
		switch {
		case passed < WindowDays:
			return "Too early to say: " + days(max(passed, 0)) + " of " + days(WindowDays) + " have passed. In the four weeks before, it earned " + money(d.Baseline) + " after its cost."
		case !d.AfterKnown:
			return "It can't be measured: some of its sales since have no cost on file."
		}
		return "It earned " + money(d.Baseline) + " after its cost in the four weeks before, and " + money(d.After) + " in the four weeks after. Refunds count on the day they were given."
	case MeasureStock:
		if !d.AfterKnown {
			return "It can't be measured: the product is gone, or has no cost on file now."
		}
		return "Money in its stock was " + money(d.Baseline) + ". It is " + money(d.After) + " now."
	}
	if !d.AfterKnown {
		return "It can't be measured: the customer is no longer on file."
	}
	return "They owed you " + money(d.Baseline) + " past due. It is " + money(d.After) + " now."
}
