package domain

import (
	"cmp"
	"fmt"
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
	// MadeToOrder: some of its lines are made-to-order dishes (#1158), whose
	// cost is the owner's estimate, not one the books hold, so its profit and
	// margin are incomplete. On the total, some row is.
	MadeToOrder bool
}

// Profit is the gross profit in cents, if the cost is known.
func (p ProductReportRow) Profit() (int64, bool) {
	if !p.CostKnown {
		return 0, false
	}
	return p.SalesCents - p.CostCents, true
}

// marginRatio is profit divided by sales. There is none without a known cost,
// with no sales to divide by, or when returns of earlier sales give back more
// cost than the period used, which would read as more than 100%.
func (p ProductReportRow) marginRatio() (float64, bool) {
	profit, ok := p.Profit()
	if !ok || p.SalesCents <= 0 || p.CostCents < 0 {
		return 0, false
	}
	return float64(profit) / float64(p.SalesCents), true
}

// Margin is the gross profit as a percentage of sales, a whole number like the
// product page's. Where that would read 100 or 0 without being exactly that,
// it has one decimal, never rounded up to 100 or down to 0.
func (p ProductReportRow) Margin() (string, bool) {
	ratio, ok := p.marginRatio()
	if !ok {
		return "", false
	}
	percent := ratio * 100
	whole := math.Round(percent)
	profit := p.SalesCents - p.CostCents
	switch {
	case whole == 100 && p.CostCents != 0:
		// Whole-number division cuts off, so 99.96 stays 99.9.
		tenths := profit * 1000 / p.SalesCents
		return fmt.Sprintf("%d.%d", tenths/10, tenths%10), true
	case whole == 0 && profit != 0:
		return fmt.Sprintf("%.1f", math.Copysign(math.Max(math.Abs(percent), 0.1), percent)), true
	}
	return fmt.Sprintf("%.0f", whole+0), true // +0 turns -0 into 0
}

// ProductReport is every product sold in a period, with the totals. The
// total's cost is known only when every product's is.
type ProductReport struct {
	Rows  []ProductReportRow
	Total ProductReportRow

	MissingCostProducts   int   // products with a line that has no cost
	MissingCostUnlisted   bool  // sales with no products listed, so no cost
	MissingCostSalesCents int64 // sales value of those lines, less returns
	MissingCostSales      int   // sales (orders) those lines are on
}

// Products counts the products in the report. The row for sales with no
// products listed is not one.
func (r ProductReport) Products() int {
	n := 0
	for _, p := range r.Rows {
		if p.ProductID > 0 {
			n++
		}
	}
	return n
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
			return p.marginRatio()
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
