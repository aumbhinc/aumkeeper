package domain

import "testing"

func TestPlanCases(t *testing.T) {
	worst, base, best := PlanCases(PlanInput{Capital: 25_000, Startup: 15_000, Revenue: 12_000, Fixed: 4_000, MarginPct: 45})
	for _, tc := range []struct {
		name      string
		got, want PlanCase
	}{
		// 9,000 x 45% = 4,050; startup 18,000 of 25,000.
		{"worst", worst, PlanCase{Startup: 18_000, Revenue: 9_000, MonthlyProfit: 50, EndingCash: 7_600, PaybackMonths: 360}},
		{"base", base, PlanCase{Startup: 15_000, Revenue: 12_000, MonthlyProfit: 1_400, EndingCash: 26_800, PaybackMonths: 11, PaysBack: true}},
		{"best", best, PlanCase{Startup: 15_000, Revenue: 15_000, MonthlyProfit: 2_750, EndingCash: 43_000, PaybackMonths: 6, PaysBack: true}},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %+v, want %+v", tc.name, tc.got, tc.want)
		}
	}
}

func TestPlanCaseEdges(t *testing.T) {
	const most = 100_000_000 // the form's limit
	for _, tc := range []struct {
		name string
		in   PlanInput
		want PlanCase
	}{
		{"no sales: every month loses the fixed costs", PlanInput{Capital: 5_000, Startup: 1_000, Fixed: 500, MarginPct: 50},
			PlanCase{Startup: 1_000, MonthlyProfit: -500, FundingGap: 2_000, EndingCash: -2_000}},
		{"short on opening day, then recovers", PlanInput{Startup: 1_000, Revenue: 1_000, MarginPct: 50},
			PlanCase{Startup: 1_000, Revenue: 1_000, MonthlyProfit: 500, FundingGap: 1_000, EndingCash: 5_000, PaybackMonths: 2, PaysBack: true}},
		{"profit of exactly zero never pays back", PlanInput{Capital: 1_000, Startup: 1_000, Revenue: 1_000, Fixed: 500, MarginPct: 50},
			PlanCase{Startup: 1_000, Revenue: 1_000}},
		{"no startup costs", PlanInput{Revenue: 1_000, MarginPct: 50},
			PlanCase{Revenue: 1_000, MonthlyProfit: 500, EndingCash: 6_000, PaysBack: true}},
		{"payback at the longest month shown", PlanInput{Startup: 120, Revenue: 1, MarginPct: 100},
			PlanCase{Startup: 120, Revenue: 1, MonthlyProfit: 1, FundingGap: 120, EndingCash: -108, PaybackMonths: 120, PaysBack: true}},
		{"the form's largest amounts", PlanInput{Capital: most, Startup: most, Revenue: most, MarginPct: 100},
			PlanCase{Startup: most, Revenue: most, MonthlyProfit: most, EndingCash: 12 * most, PaybackMonths: 1, PaysBack: true}},
	} {
		if _, got, _ := PlanCases(tc.in); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// The worst case is never better than the visitor's own numbers, and the
// best case is never worse.
func TestPlanCasesAreOrdered(t *testing.T) {
	for _, in := range []PlanInput{
		{}, {Capital: 1, Startup: 1, Revenue: 1, Fixed: 1, MarginPct: 1},
		{Capital: 2_000, Startup: 999, Revenue: 1_001, Fixed: 333, MarginPct: 33},
		{Startup: 50_000, Revenue: 7, Fixed: 90_000, MarginPct: 100},
	} {
		w, b, h := PlanCases(in)
		if w.MonthlyProfit > b.MonthlyProfit || b.MonthlyProfit > h.MonthlyProfit ||
			w.EndingCash > b.EndingCash || b.EndingCash > h.EndingCash ||
			w.FundingGap < b.FundingGap || b.FundingGap < h.FundingGap {
			t.Errorf("%+v: worst %+v, base %+v, best %+v", in, w, b, h)
		}
	}
}
