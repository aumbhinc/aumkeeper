package domain

import (
	"errors"
	"fmt"
	"math"
)

// Limits for a pricing scenario. Amounts are whole cents, so the largest
// product (units x contribution) stays far inside int64.
const (
	MaxPricingUnitCents  = 100_000_000     // $1,000,000 a unit
	MaxPricingFixedCents = 100_000_000_000 // $1,000,000,000 a month
	MaxPricingUnits      = 10_000_000      // units a month
)

// PricingScenario is the plan a member starts the three checks from:
// what one unit sells for, what it costs, the fixed costs for a month and
// the units expected in a month. Money is in cents.
type PricingScenario struct {
	PriceCents    int64 `json:"price_cents"`
	UnitCostCents int64 `json:"unit_cost_cents"`
	FixedCents    int64 `json:"fixed_cents"`
	Units         int64 `json:"units"`
}

// ErrInvalidPricingScenario is wrapped by every Validate error.
var ErrInvalidPricingScenario = errors.New("invalid pricing scenario")

// Validate rejects amounts the checks cannot use. A price of zero is
// refused because there is nothing to break even on; a unit cost above the
// price is allowed (the checks explain the loss) so a member can see it.
func (s PricingScenario) Validate() error {
	switch {
	case s.PriceCents <= 0 || s.PriceCents > MaxPricingUnitCents:
		return fmt.Errorf("%w: price must be above $0 and at most $1,000,000", ErrInvalidPricingScenario)
	case s.UnitCostCents < 0 || s.UnitCostCents > MaxPricingUnitCents:
		return fmt.Errorf("%w: unit cost must be from $0 to $1,000,000", ErrInvalidPricingScenario)
	case s.FixedCents < 0 || s.FixedCents > MaxPricingFixedCents:
		return fmt.Errorf("%w: monthly fixed costs must be from $0 to $1,000,000,000", ErrInvalidPricingScenario)
	case s.Units <= 0 || s.Units > MaxPricingUnits:
		return fmt.Errorf("%w: expected units must be from 1 to 10,000,000", ErrInvalidPricingScenario)
	// Break-even sales are break-even units x price, and break-even units
	// can be as high as the fixed costs in cents (a contribution of one cent).
	case s.FixedCents > math.MaxInt64/s.PriceCents:
		return fmt.Errorf("%w: fixed costs are too large for this price", ErrInvalidPricingScenario)
	}
	return nil
}

// ContributionCents is what each unit leaves after its own cost.
func (s PricingScenario) ContributionCents() int64 { return s.PriceCents - s.UnitCostCents }

// PricingCheckLevels are the shares of expected volume the checks compare.
var PricingCheckLevels = []int{75, 100, 125}

// PricingLevel is one row of the demand check.
type PricingLevel struct {
	Percent int
	Units   int64
	// RevenueCents and ProfitCents are for one month; ProfitCents is
	// operating profit (contribution of all units minus fixed costs) and
	// is negative for a loss.
	RevenueCents, ProfitCents int64
	// CoversBreakEven is true when Units reaches the break-even volume.
	CoversBreakEven bool
	// ShortUnits is how many more units reach break-even (0 when covered
	// or when break-even cannot be reached).
	ShortUnits int64
}

// PricingResult is the three checks for one scenario.
type PricingResult struct {
	ContributionCents int64
	// Reachable is false when contribution is zero or negative and there
	// are fixed costs to cover: more sales only deepen the loss or change
	// nothing. BreakEvenUnits and BreakEvenRevenueCents are 0 then.
	Reachable             bool
	BreakEvenUnits        int64
	BreakEvenRevenueCents int64
	Levels                []PricingLevel
	// Explanation is set when contribution is zero or negative.
	Explanation string
}

// Evaluate calculates break-even and operating profit at 75%, 100% and
// 125% of expected volume. It returns the validation error for an invalid
// scenario. Volume at each level rounds half up to a whole unit, and
// break-even units round up, so a plan never looks better than it is.
func (s PricingScenario) Evaluate() (PricingResult, error) {
	if err := s.Validate(); err != nil {
		return PricingResult{}, err
	}
	contrib := s.ContributionCents()
	r := PricingResult{ContributionCents: contrib}
	switch {
	case s.FixedCents == 0 && contrib >= 0:
		r.Reachable = true // nothing to cover
	case contrib > 0:
		r.Reachable = true
		r.BreakEvenUnits = (s.FixedCents + contrib - 1) / contrib
		r.BreakEvenRevenueCents = r.BreakEvenUnits * s.PriceCents
	}
	switch {
	case contrib < 0:
		r.Explanation = fmt.Sprintf("Each unit costs more than it sells for, so every sale loses %s. Selling more makes the loss bigger. Raise the price or lower the unit cost before testing demand.", usdCents(-contrib))
	case contrib == 0 && s.FixedCents > 0:
		r.Explanation = "Each unit sells for exactly what it costs, so sales add nothing toward fixed costs. Break-even cannot be reached. Raise the price or lower the unit cost."
	}
	for _, pct := range PricingCheckLevels {
		units := (s.Units*int64(pct) + 50) / 100
		l := PricingLevel{
			Percent: pct, Units: units,
			RevenueCents: units * s.PriceCents,
			ProfitCents:  units*contrib - s.FixedCents,
		}
		if r.Reachable {
			l.CoversBreakEven = units >= r.BreakEvenUnits
			if !l.CoversBreakEven {
				l.ShortUnits = r.BreakEvenUnits - units
			}
		}
		r.Levels = append(r.Levels, l)
	}
	return r, nil
}

// usdCents formats cents as "$1,234.50" ("-" before the $ for a loss).
func usdCents(c int64) string {
	neg := c < 0
	if neg {
		c = -c
	}
	whole := fmt.Sprintf("%d", c/100)
	var b []byte
	for i := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b = append(b, ',')
		}
		b = append(b, whole[i])
	}
	s := fmt.Sprintf("$%s.%02d", b, c%100)
	if neg {
		return "-" + s
	}
	return s
}

// Pricing check decisions.
const (
	PricingKeep   = "keep"   // keep the plan price
	PricingChange = "change" // move to the tested price
	PricingRework = "rework" // costs or demand do not work yet
)

// ValidPricingDecision reports whether d is a decision a member can record.
func ValidPricingDecision(d string) bool {
	return d == PricingKeep || d == PricingChange || d == PricingRework
}
