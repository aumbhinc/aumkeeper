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

func TestProductReportMargin(t *testing.T) {
	for _, tc := range []struct {
		sales, cost int64
		want        string
	}{
		{300, 100, "67"},
		{1000, 0, "100"},
		{50000, 200, "99.6"},
		{100000, 40, "99.9"}, // 99.96 is not rounded up to 100
		{1000, 1000, "0"},
		{1000, 996, "0.4"},
		{100000, 99960, "0.1"}, // 0.04 is not rounded down to 0
		{1000, 1004, "-0.4"},
		{100, 150, "-50"},
		{1000, -1, ""}, // returns gave back more cost than was used
		{0, 0, ""},
		{-500, -200, ""},
	} {
		got, ok := ProductReportRow{SalesCents: tc.sales, CostCents: tc.cost, CostKnown: true}.Margin()
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("sales %d cost %d: %q %v, want %q", tc.sales, tc.cost, got, ok, tc.want)
		}
	}
	// A row with no margin sorts after every row that has one.
	r := ProductReport{Rows: []ProductReportRow{
		{Name: "given back", SalesCents: 100, CostCents: -500, CostKnown: true},
		{Name: "loss", SalesCents: 100, CostCents: 200, CostKnown: true},
	}}
	if r.Sort(ProductSortMargin); r.Rows[0].Name != "loss" {
		t.Errorf("margin sort: %+v", r.Rows)
	}
}
