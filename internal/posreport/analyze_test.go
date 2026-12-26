package posreport

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func cents(n int64) *int64 { return &n }

func nov(n int) time.Time { return time.Date(2026, 11, n, 0, 0, 0, 0, time.UTC) }

// week is a report over 2 to 8 November with the given rows.
func week(lines ...Line) Report {
	return Report{Kind: ItemSales, From: nov(2), To: nov(8), Lines: lines}
}

func names(ps []Product) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

func actions(r Result) []Action {
	var out []Action
	for _, s := range r.Suggestions {
		out = append(out, s.Action)
	}
	return out
}

var rent = []Expense{{"Rent", 3000}}

// The headline figures: what is known, over how much, and when no net
// profit may be given.
func TestAnalyzeFigures(t *testing.T) {
	mug := Item{ID: 1, Name: "Mug", CostCents: cents(300)}
	undated := week(Line{Name: "A", Date: nov(2), QtyMilli: 1000, NetCents: 100, CostCents: cents(50)}, Line{Name: "A", QtyMilli: 1000, NetCents: 100, CostCents: cents(50)})
	noDays := week(Line{Name: "A", QtyMilli: 1000, NetCents: 100, CostCents: cents(50)})
	noDays.From, noDays.To = time.Time{}, time.Time{}
	withTax := week(Line{Name: "A", QtyMilli: 1000, NetCents: 108, CostCents: cents(50)})
	withTax.NetIncludesTax = true

	for _, tc := range []struct {
		name                                string
		in                                  Input
		sales, covered, cost, gross, margin int64
		coverage, net                       int64
		grossKnown                          bool
		held                                NetHeld
	}{
		{name: "costs from the report", in: Input{Expenses: rent, Report: week(
			Line{Name: "A", QtyMilli: 10_000, NetCents: 10_000, CostCents: cents(4000)})},
			sales: 10_000, covered: 10_000, cost: 4000, gross: 6000, margin: 6000, coverage: 10_000, net: 3000, grossKnown: true},
		{name: "the report's cost comes before the catalog's", in: Input{Items: []Item{mug}, Expenses: rent, Report: week(
			Line{Name: "Mug", QtyMilli: 2000, NetCents: 1000, CostCents: cents(400)})},
			sales: 1000, covered: 1000, cost: 400, gross: 600, margin: 6000, coverage: 10_000, net: -2400, grossKnown: true},
		{name: "partly known costs give no net profit", in: Input{Items: []Item{mug}, Expenses: rent, Report: week(
			Line{Name: "Mug", QtyMilli: 10_000, NetCents: 6000}, Line{Name: "Other", QtyMilli: 1000, NetCents: 2000})},
			sales: 8000, covered: 6000, cost: 3000, gross: 3000, margin: 5000, coverage: 7500, grossKnown: true, held: HeldCosts},
		{name: "a cost of 0 on a sale is unknown", in: Input{Expenses: rent, Report: week(
			Line{Name: "A", QtyMilli: 1000, NetCents: 500, CostCents: cents(0)})},
			sales: 500, held: HeldCosts},
		{name: "a refund takes back sales and cost", in: Input{Expenses: rent, Report: week(
			Line{Name: "A", QtyMilli: 3000, NetCents: 3000, CostCents: cents(1200)},
			Line{Name: "A", QtyMilli: -1000, NetCents: -1000, CostCents: cents(400)})}, // printed without its minus sign
			sales: 2000, covered: 2000, cost: 800, gross: 1200, margin: 6000, coverage: 10_000, net: -1800, grossKnown: true},
		{name: "weighed goods", in: Input{Items: []Item{mug}, Expenses: rent, Report: week(
			Line{Name: "Mug", QtyMilli: 1335, NetCents: 1000})}, // 300 x 1.335 = 400.5, rounded up
			sales: 1000, covered: 1000, cost: 401, gross: 599, margin: 5990, coverage: 10_000, net: -2401, grossKnown: true},
		{name: "no sales", in: Input{Expenses: rent, Report: week()}, held: HeldNoSales},
		{name: "sales of nothing", in: Input{Expenses: rent, Report: week(Line{Name: "A", QtyMilli: 1000, CostCents: cents(50)})},
			cost: 50, gross: -50, coverage: 10_000, net: -3050, grossKnown: true},
		{name: "days unknown", in: Input{Expenses: rent, Report: noDays},
			sales: 100, covered: 100, cost: 50, gross: 50, margin: 5000, coverage: 10_000, grossKnown: true, held: HeldPeriod},
		{name: "days known for some rows only", in: Input{Expenses: rent, Report: undated},
			sales: 200, covered: 200, cost: 100, gross: 100, margin: 5000, coverage: 10_000, grossKnown: true, held: HeldPeriod},
		{name: "sales with tax give no profit", in: Input{Expenses: rent, Report: withTax},
			sales: 108, covered: 108, cost: 50, coverage: 10_000, held: HeldTax},
		{name: "expenses not read", in: Input{Report: week(Line{Name: "A", QtyMilli: 1000, NetCents: 100, CostCents: cents(50)})},
			sales: 100, covered: 100, cost: 50, gross: 50, margin: 5000, coverage: 10_000, grossKnown: true, held: HeldNotRead},
		{name: "no expenses recorded", in: Input{Expenses: []Expense{}, Report: week(Line{Name: "A", QtyMilli: 1000, NetCents: 100, CostCents: cents(50)})},
			sales: 100, covered: 100, cost: 50, gross: 50, margin: 5000, coverage: 10_000, grossKnown: true, held: HeldNoneRecorded},
		{name: "only stock was bought", in: Input{Expenses: []Expense{{"Inventory", 9000}}, Report: week(Line{Name: "A", QtyMilli: 1000, NetCents: 100, CostCents: cents(50)})},
			sales: 100, covered: 100, cost: 50, gross: 50, margin: 5000, coverage: 10_000, grossKnown: true, held: HeldNoneRecorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Analyze(tc.in)
			got := []int64{r.SalesCents, r.CoveredCents, r.CostCents, r.GrossCents, r.MarginBP, r.CoverageBP, r.NetCents}
			want := []int64{tc.sales, tc.covered, tc.cost, tc.gross, tc.margin, tc.coverage, tc.net}
			if !reflect.DeepEqual(got, want) || r.GrossKnown != tc.grossKnown || r.Held != tc.held {
				t.Errorf("sales, covered, cost, gross, margin, coverage, net\n got %v known %v held %q\nwant %v known %v held %q",
					got, r.GrossKnown, r.Held, want, tc.grossKnown, tc.held)
			}
		})
	}
}

// Buying stock isn't taken off a second time: the cost of what was sold is
// in the gross profit already.
func TestAnalyzeLeavesOutStockPurchases(t *testing.T) {
	line := Line{Name: "A", QtyMilli: 1000, NetCents: 10_000, CostCents: cents(4000)}
	r := Analyze(Input{Report: week(line), Expenses: []Expense{
		{"Inventory", 50_000}, {"Payroll", 1500}, {" stock  Purchases", 700}, {"Rent", 1000}, {"Cost of goods sold", 9}, {"Stock photos", 5},
	}})
	if r.ExpenseCents != 2505 || r.NetCents != 3495 || len(r.StockPurchases) != 3 || len(r.Expenses) != 3 {
		t.Errorf("expenses %d net %d, left out %v", r.ExpenseCents, r.NetCents, r.StockPurchases)
	}
}

// A refund doesn't lift the share of sales with a known cost, and a share
// short of everything never reads as everything.
func TestAnalyzeCoverageWithRefunds(t *testing.T) {
	r := Analyze(Input{Report: week(
		Line{Name: "A", QtyMilli: 1000, NetCents: 1000, CostCents: cents(1)},
		Line{Name: "B", QtyMilli: -1000, NetCents: -1000})})
	if r.CoverageBP != 5000 || r.CostComplete {
		t.Errorf("coverage %d", r.CoverageBP)
	}
	r = Analyze(Input{Report: week(
		Line{Name: "A", QtyMilli: 3000, NetCents: 3000, CostCents: cents(3)},
		Line{Name: "A", QtyMilli: -1000, NetCents: -1000, CostCents: cents(-1)},
		Line{Name: "B", QtyMilli: 1000, NetCents: 1000})})
	if r.CoverageBP != 6666 {
		t.Errorf("2000 of 3000: coverage %d", r.CoverageBP)
	}
	r = Analyze(Input{Report: week(
		Line{Name: "A", QtyMilli: 1000, NetCents: 1000, CostCents: cents(1)},
		Line{Name: "Free gift", QtyMilli: 1000})})
	if r.CoverageBP != 9999 || r.CostComplete || r.Held != HeldCosts {
		t.Errorf("free item without a cost: coverage %d, held %q", r.CoverageBP, r.Held)
	}
}

func TestAnalyzeMatching(t *testing.T) {
	bar := func(v string, units int64) ItemCode { return ItemCode{Value: v, Units: units} }
	items := []Item{
		{ID: 1, Name: "Cola", Codes: []ItemCode{{Value: "COLA-1", Units: 1, SKU: true}, bar("036000291452", 1), bar("400000000022", 24)}},
		{ID: 2, Name: "Same name", Codes: []ItemCode{bar("4006381333931", 1)}},
		{ID: 3, Name: "same  NAME"},
		{ID: 4, Name: "Tea", Codes: []ItemCode{{Value: "12", Units: 1, SKU: true}}},
		{ID: 5, Name: "Tea", Archived: true},
		{ID: 6, Name: "Old mug", Archived: true},
		// One barcode with its leading zero and another without it.
		{ID: 7, Name: "Twin A", Codes: []ItemCode{bar("0071234567", 1)}},
		{ID: 8, Name: "Twin B", Codes: []ItemCode{bar("71234567", 1)}},
		// 123456789012 is a whole UPC-A, and this EAN-13 without its last digit.
		{ID: 9, Name: "Longer", Codes: []ItemCode{bar("1234567890128", 1)}},
		{ID: 10, Name: "No check digit", Codes: []ItemCode{bar("61414112345", 1)}},
	}
	for _, tc := range []struct {
		code, name string
		id         int
		how        Match
		qty        int64
	}{
		{"036000291452", "", 1, ByBarcode, 2000},
		{"0036000291452", "", 1, ByBarcode, 2000}, // as EAN-13
		{"36000291452", "", 1, ByBarcode, 2000},   // zero lost
		{"03600029145", "", 1, ByBarcode, 2000},   // check digit lost
		{"3600029145", "", 1, ByBarcode, 2000},    // both lost
		{"0 36000 29145 2", "", 1, ByBarcode, 2000},
		{"400000000022", "", 1, ByBarcode, 48_000}, // two cases of 24
		{"400638133393", "", 2, ByBarcode, 2000},
		{"614141123452", "", 10, ByBarcode, 2000}, // the catalog lacks the check digit
		{"cola-1", "", 1, BySKU, 2000},
		{"12", "", 4, BySKU, 2000},
		{"012", "", 0, Unmatched, 2000},
		{"", " COLA ", 1, ByName, 2000},
		{"999", "Cola", 1, ByName, 2000},
		{"", "same name", 0, Unmatched, 2000}, // two products
		{"", "tea", 4, ByName, 2000},          // the archived one gives way
		{"", "Old Mug", 6, ByName, 2000},
		{"071234567", "", 0, Unmatched, 2000}, // fits two
		{"0071234567", "", 7, ByBarcode, 2000},
		{"123456789012", "", 0, Unmatched, 2000}, // a whole barcode of its own
		{"036000291453", "", 0, Unmatched, 2000},
	} {
		r := Analyze(Input{Items: items, Report: week(Line{Code: tc.code, Name: tc.name, QtyMilli: 2000, NetCents: 100})})
		if len(r.Products) != 1 {
			t.Fatalf("%q %q: %d products", tc.code, tc.name, len(r.Products))
		}
		if p := r.Products[0]; p.ItemID != tc.id || p.Match != tc.how || p.QtyMilli != tc.qty {
			t.Errorf("%q %q: item %d by %d, quantity %d; want %d by %d, %d", tc.code, tc.name, p.ItemID, p.Match, p.QtyMilli, tc.id, tc.how, tc.qty)
		}
	}
}

// A case sold by its own barcode costs a case, not one unit.
func TestAnalyzePackCost(t *testing.T) {
	soda := Item{ID: 1, Name: "Soda", CostCents: cents(50), Stock: StockCounted, OnHand: 23,
		Codes: []ItemCode{{Value: "400000000015", Units: 1}, {Value: "400000000022", Units: 24}}}
	r := Analyze(Input{Items: []Item{soda}, Report: week(
		Line{Code: "400000000022", QtyMilli: 1000, NetCents: 2000}, Line{Code: "400000000015", QtyMilli: 2000, NetCents: 200})})
	if len(r.Products) != 1 || r.CostCents != 26*50 || r.TodaysCostRows != 2 || !r.Products[0].TodaysCost {
		t.Fatalf("cost %d of %+v", r.CostCents, r.Products)
	}
	if len(r.StockHints) != 1 || r.StockHints[0].QtyMilli != 26_000 {
		t.Errorf("stock hints %+v", r.StockHints)
	}
}

func TestAnalyzeLists(t *testing.T) {
	items := []Item{
		{ID: 1, Name: "Loser", CostCents: cents(120)},
		{ID: 2, Name: "Edge", CostCents: cents(90)},
		{ID: 3, Name: "Thin", CostCents: cents(91)},
		{ID: 4, Name: "No cost", Stock: StockCounted, OnHand: 10},
		{ID: 5, Name: "Never counted", CostCents: cents(1), Stock: StockNeverCounted},
		{ID: 6, Name: "Untracked", CostCents: cents(1)},
		{ID: 7, Name: "Few", CostCents: cents(1), Stock: StockCounted, OnHand: 9},
		{ID: 8, Name: "Given back", CostCents: cents(120)},
	}
	ten := func(name string, net int64) Line { return Line{Name: name, QtyMilli: 10_000, NetCents: net} }
	r := Analyze(Input{Items: items, Expenses: rent, Report: week(
		ten("Loser", 1000), ten("Edge", 1000), ten("Thin", 1000), ten("No cost", 5000), ten("Never counted", 400),
		ten("Untracked", 300), ten("Few", 200), ten("Stranger", 700),
		Line{Name: "Given back", QtyMilli: -1000, NetCents: -100})})
	for _, tc := range []struct {
		list string
		got  []Product
		want []string
	}{
		{"losing", r.Losing, []string{"Loser"}},
		{"thin", r.Thin, []string{"Thin"}}, // exactly 10% isn't thin
		{"no cost", r.NoCost, []string{"No cost"}},
		{"not in catalog", r.NotInCatalog, []string{"Stranger"}},
		{"stock", r.StockHints, []string{"Few"}}, // 10 of 10 is no difference
	} {
		if got := names(tc.got); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.list, got, tc.want)
		}
	}
	if got := names(r.Products)[0]; got != "No cost" {
		t.Errorf("top seller %q", got)
	}
	if want := []Action{ActCost, ActLoss, ActThin, ActAdd, ActStock}; !reflect.DeepEqual(actions(r), want) {
		t.Errorf("suggestions %v, want %v", actions(r), want)
	}
	links := []string{"/products/4#cost", "/products/1#pricing", "/products/3#pricing", "/addproduct", "/products/counts"}
	for i, s := range r.Suggestions {
		if s.Link != links[i] {
			t.Errorf("suggestion %d links to %s, want %s", i, s.Link, links[i])
		}
	}
}

// Tax in the sales hides thin margins but not a loss, which is only larger.
func TestAnalyzeLossWithTaxInSales(t *testing.T) {
	rep := week(Line{Name: "A", QtyMilli: 1000, NetCents: 100, CostCents: cents(150)}, Line{Name: "B", QtyMilli: 1000, NetCents: 100, CostCents: cents(95)})
	rep.NetIncludesTax = true
	r := Analyze(Input{Report: rep})
	if len(r.Losing) != 1 || len(r.Thin) != 0 || r.GrossKnown || r.MarginOK {
		t.Errorf("losing %v thin %v gross %v", names(r.Losing), names(r.Thin), r.GrossKnown)
	}
}

// The largest losses keep a place however small their sales, and a long
// report doesn't suggest a count: deliveries explain its differences.
func TestAnalyzeSuggestionLimits(t *testing.T) {
	items := []Item{{ID: 1, Name: "Few", CostCents: cents(1), Stock: StockCounted, OnHand: 1}, {ID: 2, Name: "No cost"}}
	rep := week(
		Line{Name: "Few", QtyMilli: 5000, NetCents: 90_000}, Line{Name: "No cost", QtyMilli: 5000, NetCents: 80_000},
		Line{Name: "Stranger", QtyMilli: 1000, NetCents: 70_000}, Line{Name: "Stranger 2", QtyMilli: 1000, NetCents: 70_000},
		Line{Name: "Thin 1", QtyMilli: 1000, NetCents: 60_000, CostCents: cents(59_000)},
		Line{Name: "Thin 2", QtyMilli: 1000, NetCents: 50_000, CostCents: cents(49_000)},
		Line{Name: "Loss 1", QtyMilli: 1000, NetCents: 10, CostCents: cents(30)},
		Line{Name: "Loss 2", QtyMilli: 1000, NetCents: 10, CostCents: cents(20)},
		Line{Name: "Loss 3", QtyMilli: 1000, NetCents: 10, CostCents: cents(15)})
	r := Analyze(Input{Items: items, Report: rep})
	if want := []Action{ActAdd, ActCost, ActStock, ActLoss, ActLoss}; !reflect.DeepEqual(actions(r), want) {
		t.Errorf("suggestions %v, want %v", actions(r), want)
	}
	if s := r.Suggestions[0]; s.Count != 2 || s.Cents != 140_000 || s.Link != "/products/import" {
		t.Errorf("products to add: %+v", s)
	}
	if s := r.Suggestions[2]; s.Cents != 72_000 { // 4 of the 5 sold
		t.Errorf("stock to count: %+v", s)
	}
	if r.Suggestions[3].Product.Name != "Loss 1" {
		t.Errorf("largest loss first, got %s", r.Suggestions[3].Product.Name)
	}
	rep.From = nov(1) // eight days
	if got := actions(Analyze(Input{Items: items, Report: rep})); reflect.DeepEqual(got, actions(r)) || got[2] == ActStock {
		t.Errorf("a long report still suggests a count: %v", got)
	}
}

func TestAnalyzeTotalsAndBreakdowns(t *testing.T) {
	rep := Report{Kind: DailyTotals, From: nov(2), To: nov(3), StatedNetCents: cents(3500), Lines: []Line{
		{Date: nov(3), NetCents: 2000, Category: "Fuel"}, {Date: nov(2), NetCents: 1000, Category: "fuel "}, {Date: nov(2), NetCents: 200}}}
	r := Analyze(Input{Report: rep, Expenses: rent})
	if len(r.Products) != 0 || r.DifferenceCents != 300 || *r.StatedCents != 3500 {
		t.Errorf("products %v, difference %d", r.Products, r.DifferenceCents)
	}
	if len(r.Days) != 2 || r.Days[0].Cents != 1200 || r.Days[1].Cents != 2000 {
		t.Errorf("days %+v", r.Days)
	}
	if len(r.Categories) != 2 || r.Categories[0].Label != "Fuel" || r.Categories[0].Cents != 3000 || r.Categories[1].Label != "" {
		t.Errorf("categories %+v", r.Categories)
	}
	if want := []Action{ActItems, ActTotal}; !reflect.DeepEqual(actions(r), want) {
		t.Errorf("suggestions %v, want %v", actions(r), want)
	}
	if r := Analyze(Input{Report: week(Line{Name: "A", NetCents: 1})}); r.Days != nil || r.Categories != nil {
		t.Error("a report without days or categories has lists of them")
	}
}

// No quantity means the catalog's cost can't be used, which isn't the same
// as a product without a cost.
func TestAnalyzeWithoutQuantity(t *testing.T) {
	r := Analyze(Input{Items: []Item{{ID: 1, Name: "Mug", CostCents: cents(300)}}, Report: week(Line{Name: "Mug", NetCents: 1000})})
	if r.NoQuantityRows != 1 || len(r.NoCost) != 0 || r.CostRows != 0 || r.GrossKnown {
		t.Errorf("%+v", r)
	}
}

// A currency without decimals counts whole units.
func TestMinorUnits(t *testing.T) {
	for _, tc := range []struct {
		amount float64
		exp    int
		want   int64
	}{{12.5, 2, 1250}, {1200, 0, 1200}, {1.005, 2, 100}, {-3.2, 1, -32}} {
		if got := MinorUnits(tc.amount, tc.exp); got != tc.want {
			t.Errorf("MinorUnits(%v, %d) = %d, want %d", tc.amount, tc.exp, got, tc.want)
		}
	}
	cost := MinorUnits(700, 0)
	r := Analyze(Input{Items: []Item{{ID: 1, Name: "Bento", CostCents: &cost}}, Expenses: []Expense{{"Rent", 500}},
		Report: week(Line{Name: "Bento", QtyMilli: 3000, NetCents: 3600})})
	if r.CostCents != 2100 || r.GrossCents != 1500 || r.NetCents != 1000 || r.MarginBP != 4166 {
		t.Errorf("cost %d gross %d net %d margin %d", r.CostCents, r.GrossCents, r.NetCents, r.MarginBP)
	}
}

// Numbers that don't fit leave the cost unknown; nothing wraps round.
func TestAnalyzeHugeNumbers(t *testing.T) {
	r := Analyze(Input{Items: []Item{{ID: 1, Name: "A", CostCents: cents(math.MaxInt64), Codes: []ItemCode{{Value: "X", Units: 24, SKU: true}}}},
		Report: week(Line{Code: "X", QtyMilli: math.MaxInt64 / 2, NetCents: 100}, Line{Name: "A", QtyMilli: 5000, NetCents: 100})})
	if r.CostRows != 0 || r.GrossKnown {
		t.Errorf("cost %d on %d rows", r.CostCents, r.CostRows)
	}
}

// A register's own short numbers are not AumKeeper's, and the same name on
// another barcode is another size.
func TestAnalyzeFalseMatches(t *testing.T) {
	items := []Item{
		{ID: 1, Name: "Blue mug", CostCents: cents(300), Codes: []ItemCode{{Value: "5", Units: 1, SKU: true}}},
		{ID: 2, Name: "Cola", CostCents: cents(80), Codes: []ItemCode{{Value: "049000000443", Units: 1}}},
		{ID: 3, Name: "Sea salt", CostCents: cents(100), Codes: []ItemCode{{Value: "12345670", Units: 1}}},
		{ID: 4, Name: "Tea", CostCents: cents(100), Codes: []ItemCode{{Value: "TEA", Units: 1, SKU: true}}},
		{ID: 5, Name: "Red mug", CostCents: cents(900), Codes: []ItemCode{{Value: "6", Units: 1, SKU: true}}},
	}
	for _, tc := range []struct {
		code, name string
		id         int
	}{
		{"5", "Potato chips 12 pack", 0}, // both only happen to be number 5
		{"5", "MUG BLUE 12OZ", 1},
		{"5", "", 1},
		{"5", "Red Mug", 5},         // the name says it better than the number
		{"012345678905", "Cola", 0}, // a case, say: not the bottle's cost
		{"49000000443", "CCE 20 OZ", 2},
		{"", "Cola", 2},
		{"77", "Cola", 2},
		{"1234567", "Printer paper", 0}, // seven digits, or eight without the last
		{"1234567", "SALT SEA 1KG", 3},
		{"012345678905", "Tea", 4}, // AumKeeper has no barcode to say otherwise
	} {
		r := Analyze(Input{Items: items, Report: week(Line{Code: tc.code, Name: tc.name, QtyMilli: 1000, NetCents: 500})})
		if p := r.Products[0]; p.ItemID != tc.id {
			t.Errorf("%q %q: item %d, want %d", tc.code, tc.name, p.ItemID, tc.id)
		}
	}
}

// Where the file leaves something open, no net profit is given.
func TestAnalyzeUnsureHoldsNetProfit(t *testing.T) {
	rep := week(Line{Name: "A", QtyMilli: 1000, NetCents: 10_000, CostCents: cents(4000)})
	rep.Unsure = true
	if r := Analyze(Input{Report: rep, Expenses: rent}); r.Held != HeldUnsure || r.NetCents != 0 || !r.GrossKnown {
		t.Errorf("held %q, net %d", r.Held, r.NetCents)
	}
	// So does a total of the report's own that is lower than its rows.
	for stated, want := range map[int64]NetHeld{9_999: HeldUnsure, 10_000: NetShown, 10_001: NetShown} {
		rep.Unsure, rep.StatedNetCents = false, &stated
		if r := Analyze(Input{Report: rep, Expenses: rent}); r.Held != want {
			t.Errorf("stated %d: held %q, want %q", stated, r.Held, want)
		}
	}
}
