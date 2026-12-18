package domain

import (
	"strings"
	"testing"
	"time"
)

func TestOperatingExceptionsRules(t *testing.T) {
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	got := OperatingExceptions(OperatingSignals{
		Now: now,
		Products: []ProductSignal{
			// Out of stock and selling.
			{ID: 1, Name: "Bananas", Unit: "lb", Stock: 0, Price: 0.69, Cost: 0.35, SoldRecent: 18, SoldSlowWindow: 60},
			// 14 sold in 14 days = 1 a day; 4 left = 4 days of cover.
			{ID: 2, Name: "Milk gallon", Unit: "each", Stock: 4, Price: 4.29, Cost: 2.80, SoldRecent: 14, SoldSlowWindow: 50},
			// Same, but 10 more on order: 14 days of cover, no warning.
			{ID: 3, Name: "Eggs dozen", Unit: "each", Stock: 4, Price: 3.99, Cost: 2.10, SoldRecent: 14, SoldSlowWindow: 50, OnOrder: 10},
			// No sale in 60 days, $36 at cost.
			{ID: 4, Name: "Motor oil", Unit: "qt", Stock: 6, Price: 9.99, Cost: 6.00, ListedDays: 200},
			// Same, but listed last week: too new to call slow.
			{ID: 10, Name: "Snow shovel", Unit: "each", Stock: 6, Price: 24.99, Cost: 12.00, ListedDays: 7},
			// Slow but worth less than the minimum: ignored.
			{ID: 5, Name: "Keychain", Unit: "each", Stock: 2, Price: 2.99, Cost: 1.00, ListedDays: 200},
			// Sells below cost.
			{ID: 6, Name: "Lottery sleeve", Unit: "each", Stock: 10, Price: 1.00, Cost: 1.20, SoldRecent: 3, SoldSlowWindow: 9},
			// 10% margin.
			{ID: 7, Name: "Cigarettes carton", Unit: "each", Stock: 30, Price: 70, Cost: 63, SoldRecent: 7, SoldSlowWindow: 30},
			// Healthy: nothing to say.
			{ID: 8, Name: "Chips", Unit: "bag", Stock: 40, Price: 2.49, Cost: 1.20, SoldRecent: 28, SoldSlowWindow: 120},
			// 1 sold in 14 days and 20 on hand = 280 days of cover, $100 at cost.
			{ID: 9, Name: "Antifreeze", Unit: "gal", Stock: 20, Price: 9.00, Cost: 5.00, SoldRecent: 1, SoldSlowWindow: 3},
		},
		Pickups: []PickupSignal{
			{Number: 41, Stage: "new", Since: now.Add(-3 * time.Hour)},
			{Number: 42, Stage: "preparing", Since: now.Add(-30 * time.Minute)}, // not late yet
			{Number: 44, Stage: "accepted", Since: now.Add(-150 * time.Minute)},
			{Number: 43, Stage: "ready", Since: now.Add(-26 * time.Hour)},
		},
		OpenOrders: []OpenOrderSignal{{Number: 40, Date: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)}},
		Expenses: []ExpenseSignal{
			{Name: "Utilities", MonthCents: 60000, PriorAvgCents: 40000}, // +50%, +$200
			{Name: "Supplies", MonthCents: 10500, PriorAvgCents: 10000},  // +5%: quiet
			{Name: "Repairs", MonthCents: 5000, PriorAvgCents: 0},        // no history: quiet
		},
	})

	type key struct{ kind, title string }
	seen := map[key]OperatingException{}
	for _, e := range got {
		seen[key{e.Kind, e.Title}] = e
	}
	want := []key{
		{ExceptionStockout, "Bananas"},
		{ExceptionLowCover, "Milk gallon"},
		{ExceptionExcess, "Motor oil"},
		{ExceptionExcess, "Antifreeze"},
		{ExceptionBelowCost, "Lottery sleeve"},
		{ExceptionLowMargin, "Cigarettes carton"},
		{ExceptionPickupWaiting, "Pickup ORD-0041"},
		{ExceptionPickupWaiting, "Pickup ORD-0044"},
		{ExceptionPickupUncalled, "Pickup ORD-0043"},
		{ExceptionOpenOrder, "Order ORD-0040"},
		{ExceptionExpenseRising, "Utilities"},
	}
	for _, k := range want {
		if _, ok := seen[k]; !ok {
			t.Errorf("missing %s for %s; got %+v", k.kind, k.title, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d exceptions, want %d: %+v", len(got), len(want), got)
	}
	for _, quiet := range []string{"Eggs dozen", "Keychain", "Snow shovel", "Chips", "Supplies", "Repairs", "Pickup ORD-0042"} {
		for _, e := range got {
			if e.Title == quiet {
				t.Errorf("%s should raise nothing, got %+v", quiet, e)
			}
		}
	}

	if e := seen[key{ExceptionLowCover, "Milk gallon"}]; !strings.Contains(e.Detail, "about 4 days") {
		t.Errorf("milk detail = %q", e.Detail)
	}
	if e := seen[key{ExceptionExcess, "Motor oil"}]; !strings.Contains(e.Detail, "$36.00 at cost") || e.Link != "/products/4" {
		t.Errorf("motor oil = %+v", e)
	}
	if e := seen[key{ExceptionLowMargin, "Cigarettes carton"}]; !strings.HasPrefix(e.Detail, "10% margin") {
		t.Errorf("margin detail = %q", e.Detail)
	}
	if e := seen[key{ExceptionPickupUncalled, "Pickup ORD-0043"}]; e.Detail != "Ready 26 hours ago and not collected" {
		t.Errorf("pickup detail = %q", e.Detail)
	}

	// Most severe first; within a severity, the fixed kind order.
	last := -1
	for _, e := range got {
		r := severityRank(e.Severity)*100 + kindRank(e.Kind)
		if r < last {
			t.Fatalf("exceptions out of order: %+v", got)
		}
		last = r
	}
	if got[0].Kind != ExceptionStockout {
		t.Errorf("first exception = %s, want stockout", got[0].Kind)
	}
}

func TestOperatingExceptionsCapsEachKind(t *testing.T) {
	var products []ProductSignal
	for i := 1; i <= 8; i++ {
		products = append(products, ProductSignal{ID: i, Name: string(rune('A' + i)), Stock: 0, SoldRecent: i})
	}
	got := OperatingExceptions(OperatingSignals{Now: time.Now(), Products: products})
	if len(got) != MaxExceptionsPerKind {
		t.Fatalf("got %d, want %d", len(got), MaxExceptionsPerKind)
	}
	// The best sellers come first.
	if got[0].Title != "I" || got[4].Title != "E" {
		t.Errorf("order = %v, %v", got[0].Title, got[4].Title)
	}
}

func TestDailyReportFigures(t *testing.T) {
	r := DailyReport{SalesToday: 1150, SalesYesterday: 1000, GrossProfit: 300, GrossProfitKnown: true, ExpensesToday: 120.5}
	if pct, ok := r.Change(); !ok || pct != 15 {
		t.Errorf("change = %d, %v", pct, ok)
	}
	if net, ok := r.EstimatedNet(); !ok || net != 179.5 {
		t.Errorf("net = %v, %v", net, ok)
	}
	r.SalesYesterday, r.GrossProfitKnown = 0, false
	if _, ok := r.Change(); ok {
		t.Error("no change without yesterday's sales")
	}
	if _, ok := r.EstimatedNet(); ok {
		t.Error("no net without known gross profit")
	}
	if money(1234567.8) != "$1,234,567.80" || money(-3) != "-$3.00" {
		t.Errorf("money = %s %s", money(1234567.8), money(-3))
	}
}
