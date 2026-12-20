package domain

import "time"

// AIEconomics is one UTC month's AI spending across the platform, set
// against what each business pays for its plan (#1093). Costs are in
// millicents (1/1000 of a cent), as internal/aispend records them; they are
// estimates from its price table, not invoices from the model provider.
type AIEconomics struct {
	// MonthStart is the first instant of the UTC month reported.
	MonthStart time.Time
	// Businesses that made model calls this month, costliest first.
	Businesses []AIBusinessCost
	// Features (workflows) across every business and the public website
	// helper, costliest first.
	Features []AIFeatureCost
	// Models used this month, costliest first.
	Models []AIModelCost
	// PublicCalls and PublicMillicents are the public website helper's,
	// which no business pays for.
	PublicCalls      int64
	PublicMillicents int64
	// RevenueCents is the normalized monthly revenue of every active paid
	// plan, whether or not that business used AI.
	RevenueCents int64
	// PayingBusinesses is how many businesses RevenueCents comes from.
	PayingBusinesses int64
}

// AIBusinessCost is one business's AI spending this month.
type AIBusinessCost struct {
	WorkspaceID int
	Name        string
	// Plan is the key of the business's active paid plan, or "" when it
	// pays nothing (Free, a trial, or early access).
	Plan       string
	Calls      int64
	Millicents int64
	// RevenueCents is the business's plan revenue normalized to a month
	// (weekly terms × 52 / 12), or 0 when it pays nothing.
	RevenueCents int64
}

// AIFeatureCost is one workflow's AI spending this month.
type AIFeatureCost struct {
	Feature    string
	Calls      int64
	Millicents int64
	// Repeats counts calls made within AIRepeatWindow of the previous call
	// for the same business (or the website helper) and the same workflow:
	// a sign of the same work being processed again, not proof of it.
	Repeats int64
}

// AIModelCost is one model's AI spending this month.
type AIModelCost struct {
	Model      string
	Calls      int64
	Millicents int64
}

// AIRepeatWindow is how close two calls of one workflow for one business
// must be to count as a repeat.
const AIRepeatWindow = time.Minute

// AICostAlertBasisPoints flags a paying business whose month-to-date AI
// cost reaches this share of its monthly plan revenue: 20%, a little under
// the default Intelligent AI cap of $15 on a $69 plan.
const AICostAlertBasisPoints = 2000

// CentsUp converts millicents to whole cents, rounding up, so a cost is
// never shown smaller than it is.
func CentsUp(millicents int64) int64 {
	if millicents <= 0 {
		return 0
	}
	return (millicents + 999) / 1000
}

// CostShareBasisPoints is the business's AI cost as a share of its monthly
// plan revenue, in hundredths of a percent, rounded up. ok is false when it
// pays nothing, so there is no share to take.
func (b AIBusinessCost) CostShareBasisPoints() (bp int64, ok bool) {
	if b.RevenueCents <= 0 {
		return 0, false
	}
	den := b.RevenueCents * 1000
	return (b.Millicents*10000 + den - 1) / den, true
}

// Alert reports whether the business's AI cost needs a look: it pays and
// has reached AICostAlertBasisPoints of its revenue.
func (b AIBusinessCost) Alert() bool {
	bp, ok := b.CostShareBasisPoints()
	return ok && bp >= AICostAlertBasisPoints
}

// MillicentsPerCall is the average cost of one call, rounded up.
func (f AIFeatureCost) MillicentsPerCall() int64 {
	if f.Calls <= 0 {
		return 0
	}
	return (f.Millicents + f.Calls - 1) / f.Calls
}

// TotalMillicents is everything spent on AI this month: every business and
// the public website helper.
func (e AIEconomics) TotalMillicents() int64 {
	t := e.PublicMillicents
	for _, b := range e.Businesses {
		t += b.Millicents
	}
	return t
}

// UnfundedMillicents is AI spent on businesses that pay nothing, plus the
// public website helper.
func (e AIEconomics) UnfundedMillicents() int64 {
	t := e.PublicMillicents
	for _, b := range e.Businesses {
		if b.RevenueCents <= 0 {
			t += b.Millicents
		}
	}
	return t
}

// MarginAfterAICents is monthly plan revenue less this month's AI cost so
// far (rounded up), before any other cost. It can be negative.
func (e AIEconomics) MarginAfterAICents() int64 {
	return e.RevenueCents - CentsUp(e.TotalMillicents())
}
