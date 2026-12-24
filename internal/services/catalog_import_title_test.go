package services

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// One long title used to be copied onto every variant row: 900 KB with 499
// variants kept 429 MB (#1388). It is still refused, row by row.
func TestImportLongTitleStaysSmall(t *testing.T) {
	var src strings.Builder
	src.WriteString("Handle,Title,Option1 Name,Option1 Value,Variant SKU,Variant Price\n")
	fmt.Fprintf(&src, "tea,%s,Size,s0,SKU-0,5.00\n", strings.Repeat("long title ", 80_000))
	for i := 1; i < 499; i++ {
		fmt.Fprintf(&src, "tea,,,s%d,SKU-%d,5.00\n", i, i)
	}
	svc := NewProductService(&fakeProductRepo{})
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	plan, err := svc.PlanImport(context.Background(), 1, []byte(src.String()))
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 60 {
		t.Errorf("planning allocated %d MB", mb)
	}
	if len(plan.Rows) != 499 || plan.Errors != 499 {
		t.Fatalf("%d rows, %d refused, want 499 of each", len(plan.Rows), plan.Errors)
	}
	for _, r := range plan.Rows {
		if len(r.Name) > 1000 || !strings.Contains(r.Reason, "name under 200") {
			t.Fatalf("line %d: name of %d bytes, reason %q", r.Line, len(r.Name), r.Reason)
		}
	}
}

// A name that is only long because of its spaces still fits once tidied.
func TestImportNamePaddedWithSpaces(t *testing.T) {
	name := "Green" + strings.Repeat(" ", 400) + "tea"
	plan, err := NewProductService(&fakeProductRepo{}).PlanImport(context.Background(), 1, []byte("name,price\n"+name+",5\n"))
	if err != nil || plan.Create != 1 || plan.Rows[0].product.Name != "Green tea" {
		t.Fatalf("%v %+v", err, plan)
	}
}
