package domain

import (
	"strings"
	"testing"
)

func TestProductReportSort(t *testing.T) {
	r := ProductReport{Rows: []ProductReportRow{
		{ProductID: 1, Name: "big", Units: 2, SalesCents: 900, CostCents: 800, CostKnown: true},     // profit 100, 11%
		{ProductID: 2, Name: "many", Units: 9, SalesCents: 300, CostCents: 100, CostKnown: true},    // profit 200, 67%
		{ProductID: 3, Name: "unknown", Units: 5, SalesCents: 1000},                                 // no cost
		{ProductID: 4, Name: "loss", Units: 1, SalesCents: 100, CostCents: 150, CostKnown: true},    // profit -50, -50%
		{ProductID: 5, Name: "returned", Units: -1, SalesCents: -50, CostCents: 0, CostKnown: true}, // no margin
	}}
	for order, want := range map[string]string{
		"":                "unknown big many loss returned",
		ProductSortSales:  "unknown big many loss returned",
		ProductSortUnits:  "many unknown big loss returned",
		ProductSortProfit: "many big loss returned unknown", // -50 each: more sales first
		ProductSortMargin: "many big loss unknown returned",
	} {
		r.Sort(order)
		var names []string
		for _, p := range r.Rows {
			names = append(names, p.Name)
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("sort %q: %s, want %s", order, got, want)
		}
	}
}

func TestProductReportRowUnknownCost(t *testing.T) {
	row := ProductReportRow{SalesCents: 1000}
	if _, ok := row.Profit(); ok {
		t.Error("profit for an unknown cost")
	}
	if _, ok := row.Margin(); ok {
		t.Error("margin for an unknown cost")
	}
}
