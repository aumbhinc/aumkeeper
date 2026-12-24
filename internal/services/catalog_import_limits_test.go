package services

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
)

// #1285: amounts that aren't numbers, amounts and stock too large to save,
// and a Square stock sum that would run away are row errors, never saved.
func TestImportRejectsNaNInfAndHugeFigures(t *testing.T) {
	repo := &fakeProductRepo{}
	plan := importPlan(t, repo, 1, strings.Join([]string{
		"Nan price,N1,,NaN,1,1",
		"Inf price,N2,,Inf,1,1",
		"Neg inf cost,N3,,1,-Infinity,1",
		"Huge price,N4,,10000000000,1,1",
		"Most price,N5,,9999999999.99,1,1",
		"Huge stock,N6,,1,1,1000000001",
		"Most stock,N7,,1,1,1000000000",
		"Overflow stock,N8,,1,1,99999999999999999999",
	}, "\n")+"\n")
	want := []string{ImportError, ImportError, ImportError, ImportError, ImportCreate, ImportError, ImportCreate, ImportError}
	got := outcomes(plan)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		for i, r := range plan.Rows {
			t.Logf("row %d %s: %s %s", i, r.Name, r.Outcome, r.Reason)
		}
		t.Fatalf("outcomes %v, want %v", got, want)
	}
	if r := plan.Rows[3].Reason; !strings.Contains(r, "too large") {
		t.Errorf("huge price reason %q", r)
	}
	if r := plan.Rows[5].Reason; !strings.Contains(r, "too large") {
		t.Errorf("huge stock reason %q", r)
	}
}

func TestSquareStockSumStopsAtTheLimit(t *testing.T) {
	if got := squareStock([]string{"600000000", "600000000", "1"}, []int{0, 1, 2}); got != "1200000000" {
		t.Fatalf("sum over the limit = %q, want the first total past it", got)
	}
	if got := squareStock([]string{"5", "", "7"}, []int{0, 1, 2}); got != "12" {
		t.Fatalf("ordinary sum = %q", got)
	}
}

// #1285 (reopened): the running total was checked only after each
// addition and a single whole-number cell was not capped, so cells such as
// 1e9, MaxInt64, MaxInt64 overflowed and wrapped to 999,999,998, which was
// saved silently. Each cell is now checked before it is added.
func TestSquareStockNeverWraps(t *testing.T) {
	maxInt := strconv.Itoa(math.MaxInt64)
	cases := []struct {
		name  string
		cells []string
	}{
		{"wraps round", []string{"1000000000", maxInt, maxInt}},
		{"one huge cell", []string{maxInt}},
		{"one cell just over", []string{"1000000001"}},
		{"huge cell after small", []string{"5", maxInt}},
		{"huge negative cells", []string{strconv.Itoa(math.MinInt64), strconv.Itoa(math.MinInt64)}},
	}
	for _, tc := range cases {
		cols := make([]int, len(tc.cells))
		for i := range cols {
			cols[i] = i
		}
		got := squareStock(tc.cells, cols)
		n, err := strconv.Atoi(got)
		if err == nil && n >= 0 && n <= MaxImportStock {
			t.Errorf("%s: squareStock = %q, a figure that would be saved", tc.name, got)
		}
	}
	if got := squareStock([]string{"1000000000", "0", ""}, []int{0, 1, 2}); got != "1000000000" {
		t.Errorf("total at the limit = %q", got)
	}
	if got := squareStock([]string{"10", "-3", "1,200"}, []int{0, 1, 2}); got != "1207" {
		t.Errorf("ordinary total = %q", got)
	}
}

// The whole import refuses those rows with the opening stock error and
// still imports ordinary Square totals.
func TestSquareImportRejectsOverflowingStock(t *testing.T) {
	maxInt := strconv.Itoa(math.MaxInt64)
	src := "Item Name,Variation Name,SKU,Price,Current Quantity [A],Current Quantity [B],Current Quantity [C]\n" +
		"Wrap,Regular,W1,1.00,1000000000," + maxInt + "," + maxInt + "\n" +
		"Huge,Regular,W2,1.00," + maxInt + ",,\n" +
		"Over,Regular,W3,1.00,1000000001,,\n" +
		"Sum over,Regular,W4,1.00,600000000,600000000,\n" +
		"Normal,Regular,W5,1.00,12,3,\n" +
		"At limit,Regular,W6,1.00,999999999,1,0\n"
	plan, err := NewProductService(&fakeProductRepo{}).PlanImport(context.Background(), 1, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{ImportError, ImportError, ImportError, ImportError, ImportCreate, ImportCreate}
	if got := outcomes(plan); strings.Join(got, ",") != strings.Join(want, ",") {
		for i, r := range plan.Rows {
			t.Logf("row %d %s: %s %s (stock %d)", i, r.Name, r.Outcome, r.Reason, r.product.StockQuantity)
		}
		t.Fatalf("outcomes %v, want %v", got, want)
	}
	for _, r := range plan.Rows[:4] {
		if !strings.Contains(r.Reason, "too large") {
			t.Errorf("%s: reason %q, want the too large error", r.Name, r.Reason)
		}
	}
	if s := plan.Rows[4].product.StockQuantity; s != 15 {
		t.Errorf("normal stock = %d, want 15", s)
	}
	if s := plan.Rows[5].product.StockQuantity; s != MaxImportStock {
		t.Errorf("stock at the limit = %d", s)
	}
}

// A file small enough to upload can't write a huge amount of description:
// Shopify repeats a product's description on each variant row, so one
// product with 499 variants once planned 450 MB of text (#1318 review).
// Each description is cut to MaxImportDescription characters, and the
// preview says so once.
func TestImportCutsLongDescriptions(t *testing.T) {
	long := strings.Repeat("ä", 5000) // two bytes each, so a byte cut would split one
	csv := "name,sku,description\nTea,T1," + long + "\nCup,C1,short\n"
	plan, err := NewProductService(&fakeProductRepo{}).PlanImport(context.Background(), 1, []byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Rows) != 2 || plan.Rows[0].Outcome != ImportCreate || plan.Rows[1].Outcome != ImportCreate {
		t.Fatalf("rows = %+v", outcomes(plan))
	}
	if got := plan.Rows[0].product.Description; got != strings.Repeat("ä", MaxImportDescription) {
		t.Fatalf("long description kept %d characters, want %d", len([]rune(got)), MaxImportDescription)
	}
	if plan.Rows[1].product.Description != "short" {
		t.Fatalf("short description changed to %q", plan.Rows[1].product.Description)
	}
	note := strings.Join(plan.Notes, " | ")
	if !strings.Contains(note, "1 description was longer than 2,000 characters") {
		t.Fatalf("notes = %q, want the cut explained", note)
	}

	// The Shopify case from the review: 499 variants sharing one 900 KB
	// description now plan at most 2,000 characters each.
	var b strings.Builder
	b.WriteString("Handle,Title,Body (HTML),Option1 Name,Option1 Value,Variant SKU,Variant Price\n")
	b.WriteString("big,Big,\"" + strings.Repeat("x", 900_000) + "\",Size,S0,B0,1\n")
	for i := 1; i < 499; i++ {
		b.WriteString("big,,,,S" + strconv.Itoa(i) + ",B" + strconv.Itoa(i) + ",1\n")
	}
	plan, err = NewProductService(&fakeProductRepo{}).PlanImport(context.Background(), 1, []byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, r := range plan.Rows {
		total += len(r.product.Description)
	}
	if len(plan.Rows) < 400 || total > len(plan.Rows)*MaxImportDescription*4 {
		t.Fatalf("%d rows plan %d bytes of description", len(plan.Rows), total)
	}
}
