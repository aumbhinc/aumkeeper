package domain

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// The orders the products report can be sorted in, largest first.
const (
	ProductSortSales  = "sales"
	ProductSortUnits  = "units"
	ProductSortProfit = "profit"
	ProductSortMargin = "margin"
)

// ProductReportRow is what one product sold in a period, after returns
// (#1653). Units are single units and sales are after discounts, before tax.
// When CostKnown is false, a sold or returned line has no recorded cost:
// CostCents is 0 and means nothing, and no profit or margin is given.
type ProductReportRow struct {
	ProductID  int // 0 for sales with no products listed
	SKU, Name  string
	Units      int
	SalesCents int64
	CostCents  int64
	CostKnown  bool
}

// Profit is the gross profit in cents, if the cost is known.
func (p ProductReportRow) Profit() (int64, bool) {
	if !p.CostKnown {
		return 0, false
	}
	return p.SalesCents - p.CostCents, true
}

// Margin is the gross profit as a whole percentage of sales. There is none
// without a known cost or with no sales to divide by.
func (p ProductReportRow) Margin() (int, bool) {
	profit, ok := p.Profit()
	if !ok || p.SalesCents <= 0 {
		return 0, false
	}
	return int(math.Round(float64(profit) / float64(p.SalesCents) * 100)), true
}

// ProductReport is every product sold in a period, with the totals. The
// total's cost is known only when every product's is.
type ProductReport struct {
	Rows  []ProductReportRow
	Total ProductReportRow

	MissingCostProducts   int   // products with a line that has no cost
	MissingCostSalesCents int64 // sales value of the lines sold without one
	MissingCostSales      int   // sales (orders) those lines are on
}

// Sort orders the rows largest first by one of the ProductSort values
// (anything else means sales). Rows with no profit or margin go last.
func (r *ProductReport) Sort(order string) {
	key := func(p ProductReportRow) (float64, bool) {
		switch order {
		case ProductSortUnits:
			return float64(p.Units), true
		case ProductSortProfit:
			v, ok := p.Profit()
			return float64(v), ok
		case ProductSortMargin:
			if v, ok := p.Profit(); ok && p.SalesCents > 0 {
				return float64(v) / float64(p.SalesCents), true
			}
			return 0, false
		}
		return float64(p.SalesCents), true
	}
	slices.SortFunc(r.Rows, func(a, b ProductReportRow) int {
		av, aok := key(a)
		bv, bok := key(b)
		if aok != bok {
			if aok {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(bv, av), cmp.Compare(b.SalesCents, a.SalesCents),
			cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ProductID, b.ProductID))
	})
}
