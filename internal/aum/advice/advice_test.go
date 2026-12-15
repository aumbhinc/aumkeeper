package advice

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func d(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func base() Input {
	return Input{From: d("2026-11-16"), To: d("2026-12-15"), Days: 30}
}

func find(t *testing.T, r Result, kind string, product int64) Recommendation {
	t.Helper()
	for _, x := range r.Recommendations {
		if x.Kind == kind && x.ProductID == product {
			return x
		}
	}
	t.Fatalf("no %s recommendation for product %d in %+v", kind, product, r.Recommendations)
	return Recommendation{}
}

func hasBasis(cs []Claim, b Basis) bool {
	for _, c := range cs {
		if c.Basis == b {
			return true
		}
	}
	return false
}

func TestMissingCostsStatesNoProfit(t *testing.T) {
	in := base()
	in.Products = []ProductWindow{{ProductID: 1, Name: "Green tea", Lines: 10, LinesMissingCost: 4, Units: 25, RevenueCents: 50000, KnownCostCents: 9000}}
	r, err := Recommend(in)
	if err != nil {
		t.Fatal(err)
	}
	x := find(t, r, KindMissingCosts, 1)
	if x.AtStakeCents != nil {
		t.Fatal("a product with unknown costs must not get a money figure")
	}
	b, _ := json.Marshal(x)
	for _, bad := range []string{"margin of", "gross loss", "gross profit", "earns"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("missing-cost advice states profit (%q): %s", bad, b)
		}
	}
	if len(r.Recommendations) != 1 {
		t.Fatalf("got %d recommendations, want only the missing-cost one", len(r.Recommendations))
	}
}

func TestLossMaking(t *testing.T) {
	in := base()
	in.Products = []ProductWindow{{ProductID: 2, Name: "Oat milk", Lines: 6, Units: 30, RevenueCents: 9000, KnownCostCents: 12500}}
	r, _ := Recommend(in)
	x := find(t, r, KindLossMaking, 2)
	if x.AtStakeCents == nil || *x.AtStakeCents != 3500 {
		t.Fatalf("at stake = %v, want 3500", x.AtStakeCents)
	}
	if !hasBasis(x.Facts, BasisRecord) || !hasBasis(x.Assumptions, BasisAssumption) {
		t.Fatalf("facts and assumptions must be tagged: %+v", x)
	}
	for _, c := range x.Facts {
		if c.Basis != BasisRecord {
			t.Fatalf("a fact must be from records: %+v", c)
		}
	}
	if len(x.Evidence) == 0 || x.Evidence[0].Rows != 6 {
		t.Fatalf("evidence = %+v", x.Evidence)
	}
}

func TestBelowTargetMargin(t *testing.T) {
	in := base()
	target := int64(4000)
	in.TargetMarginBps, in.TargetMemoryID = &target, 77
	// 30% margin: revenue 10000, cost 7000. For 40% the revenue must be
	// 7000 / 0.6 = 11666.67, rounded up to 11667: 1667 more.
	in.Products = []ProductWindow{{ProductID: 3, Name: "Latte beans", Lines: 8, Units: 40, RevenueCents: 10000, KnownCostCents: 7000}}
	r, _ := Recommend(in)
	x := find(t, r, KindBelowTarget, 3)
	if x.AtStakeCents == nil || *x.AtStakeCents != 1667 {
		t.Fatalf("gap = %v, want 1667", x.AtStakeCents)
	}
	if !hasBasis(x.Context, BasisStated) || x.Context[0].MemoryID != 77 {
		t.Fatalf("the goal must be shown as stated, from memory 77: %+v", x.Context)
	}
	var volume bool
	for _, a := range x.Assumptions {
		if strings.Contains(a.Text, "same number of units") {
			volume = true
		}
	}
	if !volume {
		t.Fatal("the same-volume assumption must be listed")
	}
	if len(r.Unknowns) != 0 {
		t.Fatalf("unknowns = %+v", r.Unknowns)
	}
}

func TestNoGoalMeansNoMarginJudgement(t *testing.T) {
	in := base()
	in.Products = []ProductWindow{{ProductID: 3, Name: "Latte beans", Lines: 8, Units: 40, RevenueCents: 10000, KnownCostCents: 9500}}
	r, _ := Recommend(in)
	for _, x := range r.Recommendations {
		if x.Kind == KindBelowTarget {
			t.Fatal("no goal is saved, so there is nothing to be below")
		}
	}
	if len(r.Unknowns) != 1 || r.Unknowns[0].Basis != BasisStated || !strings.Contains(r.Unknowns[0].Text, "No margin goal") {
		t.Fatalf("unknowns = %+v", r.Unknowns)
	}
}

func TestRestockPriority(t *testing.T) {
	in := base()
	target := int64(1000)
	in.TargetMarginBps = &target
	in.Products = []ProductWindow{{ProductID: 4, Name: "Cold brew", Lines: 20, Units: 20, RevenueCents: 8000, KnownCostCents: 3000, StockUnits: 5, ReorderLevel: 10}}
	r, _ := Recommend(in)
	x := find(t, r, KindRestock, 4)
	if !strings.Contains(x.Action, "about 7 days") { // 5 * 30 / 20
		t.Fatalf("action = %q", x.Action)
	}
	if x.AtStakeCents != nil {
		t.Fatal("restock must not forecast a profit figure")
	}
	if !hasBasis(x.Assumptions, BasisAssumption) {
		t.Fatal("the pace assumption must be listed")
	}
}

func TestIdleStock(t *testing.T) {
	in := base()
	in.Products = []ProductWindow{
		{ProductID: 5, Name: "Old mug", StockUnits: 12, CatalogUnitCostCents: 450, AgeDays: 200},
		{ProductID: 6, Name: "New mug", StockUnits: 12, CatalogUnitCostCents: 450, AgeDays: 5},
		{ProductID: 7, Name: "No cost mug", StockUnits: 12, AgeDays: 200},
	}
	r, _ := Recommend(in)
	x := find(t, r, KindIdleStock, 5)
	if x.AtStakeCents == nil || *x.AtStakeCents != 5400 {
		t.Fatalf("tied = %v, want 5400", x.AtStakeCents)
	}
	if len(r.Recommendations) != 1 {
		t.Fatalf("a new product and a product with no cost must not be called idle: %+v", r.Recommendations)
	}
}

func TestDecisionsAreShownNotHidden(t *testing.T) {
	in := base()
	in.Products = []ProductWindow{{ProductID: 2, Name: "Oat milk", Lines: 6, Units: 30, RevenueCents: 9000, KnownCostCents: 12500}}
	in.Decisions = []Decision{
		{MemoryID: 9, ProductID: 2, Text: "Keep the price until the supplier deal ends", On: d("2026-12-01")},
		{MemoryID: 8, ProductID: 2, Text: "Too old to mention", On: d("2026-01-01")},
		{MemoryID: 7, ProductID: 99, Text: "Other product", On: d("2026-12-01")},
	}
	r, _ := Recommend(in)
	x := find(t, r, KindLossMaking, 2)
	if len(x.Context) != 1 || x.Context[0].MemoryID != 9 || x.Context[0].Basis != BasisStated {
		t.Fatalf("context = %+v", x.Context)
	}
}

func TestOrderingCapAndDeterminism(t *testing.T) {
	in := base()
	for i := int64(1); i <= 14; i++ {
		in.Products = append(in.Products, ProductWindow{ProductID: i, Name: "P", Lines: 2, Units: 2, RevenueCents: 100, KnownCostCents: 100 + i*100})
	}
	a, _ := Recommend(in)
	b, _ := Recommend(in)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatal("same input gave different output")
	}
	if a.Total != 14 || len(a.Recommendations) != MaxRecommendations {
		t.Fatalf("total %d, shown %d", a.Total, len(a.Recommendations))
	}
	for i := 1; i < len(a.Recommendations); i++ {
		if a.Recommendations[i-1].Priority < a.Recommendations[i].Priority {
			t.Fatal("not ordered by money at stake")
		}
	}
}

func TestReturnsAreDisclosed(t *testing.T) {
	in := base()
	in.ReversedOrders = 3
	r, _ := Recommend(in)
	var saw bool
	for _, u := range r.Unknowns {
		if u.Basis == BasisRecord && strings.Contains(u.Text, "3 orders with returns") {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("unknowns = %+v", r.Unknowns)
	}
}

func TestInvalidInput(t *testing.T) {
	bad := []Input{
		{From: d("2026-12-15"), To: d("2026-11-16"), Days: 30},
		{From: d("2026-11-16"), To: d("2026-12-15"), Days: 0},
	}
	zero, hundred := int64(0), int64(10000)
	g := base()
	g.TargetMarginBps = &zero
	h := base()
	h.TargetMarginBps = &hundred
	k := base()
	k.Products = []ProductWindow{{ProductID: 1, Lines: 1, LinesMissingCost: 2}}
	bad = append(bad, g, h, k)
	for i, in := range bad {
		if _, err := Recommend(in); err == nil {
			t.Fatalf("case %d: want an error", i)
		}
	}
}

func TestMoney(t *testing.T) {
	for in, want := range map[int64]string{0: "$0.00", 5: "$0.05", 1234: "$12.34", -3500: "-$35.00"} {
		if got := Money(in); got != want {
			t.Fatalf("Money(%d) = %q, want %q", in, got, want)
		}
	}
}
