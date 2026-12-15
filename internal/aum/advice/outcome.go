package advice

import (
	"errors"
	"fmt"
	"time"
)

// The outcome ledger (#652) records what happened after a decision. Its
// only source of numbers is the business's own records: the server reads
// the same product's fulfilled orders for the window before the decision
// and the window after it, and compares them. A person or a model cannot
// type a result in, so a result cannot be made up.

// Outcome statuses.
const (
	// OutcomePending: the window after the decision has not finished.
	OutcomePending = "pending"
	// OutcomeMeasured: both windows have sales and complete costs.
	OutcomeMeasured = "measured"
	// OutcomeUnverifiable: the records cannot support a comparison; the
	// reason says why. No figure is given.
	OutcomeUnverifiable = "unverifiable"
)

// ProfitBasis says what the profit figures rest on. Only "estimated" is
// produced: it uses the catalog cost captured at each sale. A reconciled
// figure would need purchases matched to sales, which is not built.
const ProfitBasis = "estimated"

// MaxOutcomeDays bounds a measurement window.
const MaxOutcomeDays = 90

// Totals is one product's fulfilled sales over one window.
type Totals struct {
	Lines, LinesMissingCost, Units int64
	RevenueCents, KnownCostCents   int64
}

// Outcome is the comparison of the window before a decision with the
// window after it.
type Outcome struct {
	Status string `json:"status"`
	// Reason explains pending and unverifiable.
	Reason      string `json:"reason,omitempty"`
	ProfitBasis string `json:"profit_basis"`
	// The figures are set only when Status is measured.
	BaselineProfitCents *int64 `json:"baseline_profit_cents,omitempty"`
	AfterProfitCents    *int64 `json:"after_profit_cents,omitempty"`
	ChangeCents         *int64 `json:"change_cents,omitempty"`
	BaselineUnits       int64  `json:"baseline_units"`
	AfterUnits          int64  `json:"after_units"`
	Days                int    `json:"days"`
	// Caveats say what the figures do not show.
	Caveats []string `json:"caveats"`
}

var outcomeCaveats = []string{
	"Compares two windows of equal length. It does not prove the decision caused the change: season, promotions, price changes elsewhere and stock-outs also move profit.",
	costCaveat,
}

// Windows returns the inclusive dates measured for a decision made on the
// given date: the days dates before it, and the days dates from it.
func Windows(decision time.Time, days int) (beforeFrom, beforeTo, afterFrom, afterTo time.Time, err error) {
	if days < 1 || days > MaxOutcomeDays {
		return beforeFrom, beforeTo, afterFrom, afterTo, fmt.Errorf("advice: window must be 1 to %d days", MaxOutcomeDays)
	}
	d := time.Date(decision.Year(), decision.Month(), decision.Day(), 0, 0, 0, 0, time.UTC)
	return d.AddDate(0, 0, -days), d.AddDate(0, 0, -1), d, d.AddDate(0, 0, days-1), nil
}

// Measure compares the windows. today is the business's current date. It
// returns an outcome with no figures unless the records support them.
func Measure(decision time.Time, days int, today time.Time, before, after Totals) (Outcome, error) {
	_, _, _, afterTo, err := Windows(decision, days)
	if err != nil {
		return Outcome{}, err
	}
	for _, t := range []Totals{before, after} {
		if t.Lines < 0 || t.LinesMissingCost < 0 || t.LinesMissingCost > t.Lines || t.Units < 0 || t.RevenueCents < 0 || t.KnownCostCents < 0 {
			return Outcome{}, errors.New("advice: invalid totals")
		}
	}
	o := Outcome{ProfitBasis: ProfitBasis, BaselineUnits: before.Units, AfterUnits: after.Units, Days: days, Caveats: outcomeCaveats}
	day := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)

	switch {
	case !day.After(afterTo):
		o.Status = OutcomePending
		o.Reason = fmt.Sprintf("The %d days after the decision end on %s.", days, afterTo.Format("2006-01-02"))
	case before.Lines == 0:
		o.Status = OutcomeUnverifiable
		o.Reason = fmt.Sprintf("The product had no sales in the %d days before the decision, so there is nothing to compare with.", days)
	case after.Lines == 0:
		o.Status = OutcomeUnverifiable
		o.Reason = fmt.Sprintf("The product had no sales in the %d days after the decision.", days)
	case before.LinesMissingCost > 0 || after.LinesMissingCost > 0:
		o.Status = OutcomeUnverifiable
		o.Reason = fmt.Sprintf("%d sale lines in the two windows have no recorded cost, so profit cannot be compared.", before.LinesMissingCost+after.LinesMissingCost)
	default:
		o.Status = OutcomeMeasured
		b, a := before.RevenueCents-before.KnownCostCents, after.RevenueCents-after.KnownCostCents
		c := a - b
		o.BaselineProfitCents, o.AfterProfitCents, o.ChangeCents = &b, &a, &c
	}
	return o, nil
}
