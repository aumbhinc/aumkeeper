// Package advice turns a business's own records and saved memory into
// profitability recommendations that show their evidence (#642, #652).
//
// The rules are deterministic arithmetic over the business's orders,
// catalog costs and stock. No model writes a number here, so a figure
// can only come from a record. Every statement is tagged with its basis:
//
//   - record: computed from the business's own records, with the window
//     and rows that produced it;
//   - stated: something a person told Aum and saved as memory, not
//     checked against records;
//   - assumption: a condition the figure depends on, for example that the
//     volume stays the same at a new price. Assumptions are never shown
//     as facts.
//
// Like the dashboard's gross profit (repository.ProfitSnapshot), nothing
// here states a profit for a product with any sale line that has no cost:
// it recommends entering the cost instead. Costs are the catalog cost
// captured at each sale, an operating estimate and not inventory-ledger
// profit, and every figure that rests on them says so.
//
// This package imports only the standard library so the rules can be
// tested without a database.
package advice

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Basis says what a statement rests on.
type Basis string

const (
	BasisRecord     Basis = "record"
	BasisStated     Basis = "stated"
	BasisAssumption Basis = "assumption"
)

// Claim is one statement and what it rests on.
type Claim struct {
	Basis Basis  `json:"basis"`
	Text  string `json:"text"`
	// MemoryID names the saved memory a stated claim comes from.
	MemoryID int64 `json:"memory_id,omitempty"`
}

// Evidence names the records a recommendation was computed from, so a
// person can check it.
type Evidence struct {
	Table     string `json:"table"`
	Filter    string `json:"filter"`
	Rows      int64  `json:"rows"`
	ProductID int64  `json:"product_id,omitempty"`
}

// Recommendation kinds.
const (
	KindMissingCosts = "missing_costs"
	KindLossMaking   = "loss_making"
	KindBelowTarget  = "below_target_margin"
	KindRestock      = "restock_priority"
	KindIdleStock    = "idle_stock"
)

// Recommendation is one suggested action and why.
type Recommendation struct {
	Kind      string `json:"kind"`
	ProductID int64  `json:"product_id"`
	Product   string `json:"product"`
	Title     string `json:"title"`
	Action    string `json:"action"`
	// AtStakeCents is set only when it is computed from records (for
	// example the loss already made, or the cash tied up). Whatever it
	// assumes is listed under Assumptions. It is never a forecast of
	// profit.
	AtStakeCents *int64 `json:"at_stake_cents,omitempty"`
	// Priority orders recommendations: money involved, largest first.
	Priority    int64      `json:"priority"`
	Facts       []Claim    `json:"facts"`
	Assumptions []Claim    `json:"assumptions,omitempty"`
	Context     []Claim    `json:"context,omitempty"`
	Evidence    []Evidence `json:"evidence"`
}

// ProductWindow is what one product's records say over the window.
type ProductWindow struct {
	ProductID int64
	SKU, Name string
	// Lines are fulfilled order lines in the window; LinesMissingCost are
	// those with no captured cost.
	Lines, LinesMissingCost int64
	// Units are stock units sold (quantity times pack units).
	Units        int64
	RevenueCents int64
	// KnownCostCents is the sum of captured costs; it is a complete cost
	// only when LinesMissingCost is zero.
	KnownCostCents       int64
	StockUnits           int64
	ReorderLevel         int64
	CatalogUnitCostCents int64
	// AgeDays is how long the product has existed.
	AgeDays int64
}

// Decision is a person's saved decision about a product.
type Decision struct {
	MemoryID  int64
	ProductID int64
	Text      string
	On        time.Time
}

// Input is everything the rules read.
type Input struct {
	// From and To are the inclusive dates the window covers; Days is how
	// many.
	From, To time.Time
	Days     int
	Products []ProductWindow
	// ReversedOrders is how many orders were left out of the per-product
	// figures because they had returns.
	ReversedOrders int64
	// TargetMarginBps is the saved gross-margin objective in basis points
	// (4000 is 40%); nil when none is saved. TargetMemoryID is its memory.
	TargetMarginBps *int64
	TargetMemoryID  int64
	// TargetBasis is how sure the business is of the goal: stated or an
	// assumption. Empty means stated.
	TargetBasis Basis
	Decisions   []Decision
}

// Result is the recommendations with what Aum could not tell.
type Result struct {
	From            string           `json:"from"`
	To              string           `json:"to"`
	Days            int              `json:"days"`
	Recommendations []Recommendation `json:"recommendations"`
	// Total counts every recommendation found; Recommendations holds at
	// most MaxRecommendations of them.
	Total    int     `json:"total"`
	Unknowns []Claim `json:"unknowns,omitempty"`
}

// MaxRecommendations bounds one answer.
const MaxRecommendations = 10

// decisionMemory is how long a saved decision is shown beside a new
// recommendation about the same product.
const decisionMemory = 90 * 24 * time.Hour

// costCaveat is the limit every profit figure carries.
const costCaveat = "Costs are the catalog cost captured when each sale was made. They are an estimate, not a match to what was paid for stock."

// Money formats cents as dollars.
func Money(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return fmt.Sprintf("%s$%d.%02d", sign, c/100, c%100)
}

func pct(bps int64) string {
	neg := ""
	if bps < 0 {
		neg, bps = "-", -bps
	}
	return fmt.Sprintf("%s%d.%d%%", neg, bps/100, (bps%100)/10)
}

// marginBps is gross margin in basis points, rounded down; ok is false when
// there is no revenue to measure it against.
func marginBps(revenue, cost int64) (int64, bool) {
	if revenue <= 0 {
		return 0, false
	}
	return (revenue - cost) * 10000 / revenue, true
}

func (in Input) validate() error {
	if in.Days <= 0 || in.To.Before(in.From) {
		return errors.New("advice: invalid window")
	}
	if in.TargetMarginBps != nil && (*in.TargetMarginBps <= 0 || *in.TargetMarginBps >= 10000) {
		return errors.New("advice: target margin must be between 0% and 100%")
	}
	for _, p := range in.Products {
		if p.Lines < 0 || p.LinesMissingCost < 0 || p.LinesMissingCost > p.Lines || p.Units < 0 ||
			p.RevenueCents < 0 || p.KnownCostCents < 0 || p.StockUnits < 0 || p.ReorderLevel < 0 ||
			p.CatalogUnitCostCents < 0 || p.AgeDays < 0 {
			return fmt.Errorf("advice: invalid figures for product %d", p.ProductID)
		}
	}
	return nil
}

func goalBasis(b Basis) Basis {
	if b == BasisAssumption {
		return BasisAssumption
	}
	return BasisStated
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func window(in Input) string {
	return fmt.Sprintf("fulfilled orders %s to %s", in.From.Format("2006-01-02"), in.To.Format("2006-01-02"))
}

// Recommend applies the rules. The same input always gives the same
// output.
func Recommend(in Input) (Result, error) {
	if err := in.validate(); err != nil {
		return Result{}, err
	}
	res := Result{From: in.From.Format("2006-01-02"), To: in.To.Format("2006-01-02"), Days: in.Days}
	var recs []Recommendation

	for _, p := range in.Products {
		name := p.Name
		if name == "" {
			name = p.SKU
		}
		sold := Evidence{Table: "order_items", Filter: window(in) + ", this product", Rows: p.Lines, ProductID: p.ProductID}
		stock := Evidence{Table: "products", Filter: "current stock and reorder level", Rows: 1, ProductID: p.ProductID}
		var r *Recommendation

		switch {
		case p.Lines > 0 && p.LinesMissingCost > 0:
			r = &Recommendation{
				Kind: KindMissingCosts, Title: fmt.Sprintf("%s: profit cannot be calculated", name),
				Action:   fmt.Sprintf("Enter the cost of %s on its product page. Until then Aum will not state a margin for it.", name),
				Priority: p.RevenueCents,
				Facts: []Claim{{BasisRecord, fmt.Sprintf("%d of %d sale lines for %s in the last %d days have no recorded cost.", p.LinesMissingCost, p.Lines, name, in.Days), 0},
					{BasisRecord, fmt.Sprintf("It sold %d units for %s in that time.", p.Units, Money(p.RevenueCents)), 0}},
				Evidence: []Evidence{sold},
			}

		case p.Lines > 0:
			profit := p.RevenueCents - p.KnownCostCents
			m, hasMargin := marginBps(p.RevenueCents, p.KnownCostCents)
			facts := []Claim{{BasisRecord, fmt.Sprintf("%s sold %d units for %s at a recorded cost of %s over %d days.", name, p.Units, Money(p.RevenueCents), Money(p.KnownCostCents), in.Days), 0}}
			assume := []Claim{{BasisAssumption, costCaveat, 0}}

			switch {
			case profit < 0:
				loss := -profit
				facts = append(facts, Claim{BasisRecord, fmt.Sprintf("That is a gross loss of %s on these sales.", Money(loss)), 0})
				r = &Recommendation{
					Kind: KindLossMaking, Title: fmt.Sprintf("%s sold below cost", name),
					Action:       fmt.Sprintf("Check the price and the cost of %s. Sales of it are losing money before any other expense.", name),
					Priority:     loss,
					AtStakeCents: &loss,
					Facts:        facts, Assumptions: assume, Evidence: []Evidence{sold},
				}

			case in.TargetMarginBps != nil && hasMargin && m < *in.TargetMarginBps:
				// Revenue needed for the target at the same cost:
				// cost / (1 - target). Rounded up so it meets the target.
				t := *in.TargetMarginBps
				need := (p.KnownCostCents*10000 + (10000 - t) - 1) / (10000 - t)
				gap := need - p.RevenueCents
				facts = append(facts, Claim{BasisRecord, fmt.Sprintf("Its gross margin was %s.", pct(m)), 0},
					Claim{BasisRecord, fmt.Sprintf("At the same cost, %s of revenue on these sales would reach %s, which is %s more.", Money(need), pct(t), Money(gap)), 0})
				assume = append(assume, Claim{BasisAssumption, "The same number of units would sell at a higher price.", 0})
				r = &Recommendation{
					Kind: KindBelowTarget, Title: fmt.Sprintf("%s earns %s, below your %s goal", name, pct(m), pct(t)),
					Action:       fmt.Sprintf("Consider a price increase or a cheaper supplier for %s. Check how customers react before changing it everywhere.", name),
					Priority:     gap,
					AtStakeCents: &gap,
					Facts:        facts, Assumptions: assume,
					Context:  []Claim{{goalBasis(in.TargetBasis), fmt.Sprintf("Your saved goal is a gross margin of %s.", pct(t)), in.TargetMemoryID}},
					Evidence: []Evidence{sold},
				}

			case p.ReorderLevel > 0 && p.StockUnits <= p.ReorderLevel && p.Units > 0 && profit > 0:
				cover := p.StockUnits * int64(in.Days) / p.Units
				facts = append(facts, Claim{BasisRecord, fmt.Sprintf("It earned %s of gross profit and now has %d in stock, at or below its reorder level of %d.", Money(profit), p.StockUnits, p.ReorderLevel), 0})
				assume = append(assume, Claim{BasisAssumption, fmt.Sprintf("Sales continue at the pace of the last %d days, so stock lasts about %d %s.", in.Days, cover, plural(cover, "day", "days")), 0})
				r = &Recommendation{
					Kind: KindRestock, Title: fmt.Sprintf("Reorder %s: it earns profit and is running low", name),
					Action:   fmt.Sprintf("Reorder %s soon. At the recent pace it sells out in about %d %s.", name, cover, plural(cover, "day", "days")),
					Priority: profit,
					Facts:    facts, Assumptions: assume, Evidence: []Evidence{sold, stock},
				}
			}

		case p.StockUnits > 0 && p.CatalogUnitCostCents > 0 && p.AgeDays >= int64(in.Days):
			tied := p.StockUnits * p.CatalogUnitCostCents
			r = &Recommendation{
				Kind: KindIdleStock, Title: fmt.Sprintf("%s has not sold in %d days", name, in.Days),
				Action:       fmt.Sprintf("Consider a promotion or a bundle for %s, and hold off reordering it.", name),
				Priority:     tied,
				AtStakeCents: &tied,
				Facts: []Claim{{BasisRecord, fmt.Sprintf("%s has %d units in stock and no fulfilled sales in the last %d days.", name, p.StockUnits, in.Days), 0},
					{BasisRecord, fmt.Sprintf("At its catalog cost that stock is worth %s.", Money(tied)), 0}},
				Assumptions: []Claim{{BasisAssumption, "The catalog cost is close to what was paid for this stock.", 0}},
				Evidence:    []Evidence{{Table: "order_items", Filter: window(in) + ", this product", Rows: 0, ProductID: p.ProductID}, stock},
			}
		}

		if r == nil {
			continue
		}
		r.ProductID, r.Product = p.ProductID, name
		for _, d := range in.Decisions {
			if d.ProductID == p.ProductID && !d.On.Before(in.To.Add(-decisionMemory)) {
				r.Context = append(r.Context, Claim{BasisStated, fmt.Sprintf("On %s you saved this decision about it: %s", d.On.Format("2006-01-02"), d.Text), d.MemoryID})
			}
		}
		recs = append(recs, *r)
	}

	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].Priority != recs[j].Priority {
			return recs[i].Priority > recs[j].Priority
		}
		if recs[i].Kind != recs[j].Kind {
			return recs[i].Kind < recs[j].Kind
		}
		return recs[i].ProductID < recs[j].ProductID
	})
	res.Total = len(recs)
	if len(recs) > MaxRecommendations {
		recs = recs[:MaxRecommendations]
	}
	res.Recommendations = recs

	if in.TargetMarginBps == nil {
		res.Unknowns = append(res.Unknowns, Claim{BasisStated, "No margin goal is saved, so Aum cannot judge margins against what you want. Tell Aum your target gross margin.", 0})
	}
	if in.ReversedOrders > 0 {
		res.Unknowns = append(res.Unknowns, Claim{BasisRecord, fmt.Sprintf("%d %s with returns %s left out of the per-product figures.", in.ReversedOrders, plural(in.ReversedOrders, "order", "orders"), plural(in.ReversedOrders, "was", "were")), 0})
	}
	if len(in.Products) == 0 {
		res.Unknowns = append(res.Unknowns, Claim{BasisRecord, "There are no products to analyse yet.", 0})
	}
	return res, nil
}
