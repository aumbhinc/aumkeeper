package services

import (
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
