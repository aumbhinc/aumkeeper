package services

import (
	"context"
	"slices"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

// doubted plans a CSV file against a catalog and gives each row that is
// pointed out as "line: reason".
func doubted(t *testing.T, src string, catalog ...domain.Product) []string {
	t.Helper()
	r, ok := reading(t, src, ImportMapping{})
	if !ok {
		t.Fatalf("%q: %s", src, r.broken)
	}
	plan, err := NewProductService(&fakeProductRepo{created: catalog}).planTable(context.Background(), 1, r.table)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, row := range plan.Rows {
		if row.Doubt != "" {
			out = append(out, strings.Join([]string{two(row.Line), row.Outcome, row.Doubt}, ": "))
		}
	}
	return out
}

// two is n with two digits.
func two(n int) string { return string(rune('0'+n/10%10)) + string(rune('0'+n%10)) }

// The three rows of #1420, each in an otherwise ordinary file: the right
// number of values, read wrongly, and pointed out with the reason. None is
// refused for it.
func TestImportPointsOutRowsThatBreakThePattern(t *testing.T) {
	const ordinary = "name,price,stock,notes\nTea,2.50,7,good\nMug,3.25,1,new\nPan,4.99,3,on sale\nCup,1.75,9,\nBowl,6.10,2,\n"
	for row, want := range map[string]string{
		"TV,2,99,5":     "Its price, 2, has no cents",
		"TV,1.250,00,5": "It has 5 in “notes”, where the other rows have words",
		"TV,2.50,1,250": "It has 250 in “notes”",
	} {
		got := doubted(t, ordinary+row+"\n")
		if len(got) != 1 || !strings.HasPrefix(got[0], "07: create: ") || !strings.Contains(got[0], want) {
			t.Errorf("%s: %q, want line 7 with %q", row, got, want)
		}
	}
	// Both reasons apply: the first is given.
	if got := doubted(t, ordinary+"TV,2,99,5\n"); !strings.Contains(got[0], "a comma may have split it") {
		t.Errorf("%q", got)
	}
}

// Ordinary files are left alone: whole prices that are the file's own way,
// numbers in a column of numbers, codes, sizes, a workbook, and a shop's own
// export.
func TestImportLeavesOrdinaryFilesAlone(t *testing.T) {
	for _, src := range []string{
		"name,price,stock,notes\nTea,2,7,good\nMug,3,1,new\nPan,5,3,sale\nCup,1.75,9,\n",                             // whole prices are usual here
		"name,price,stock,aisle\nTea,2.50,7,4\nMug,3.25,1,5\nPan,4.99,3,12\nCup,1.75,9,B\n",                          // aisles are numbers
		"name,sku,price,size\nTea,TEA-1,2.50,small\nMug,1234,3.25,large\nPan,PAN-1,4.99,medium\nCup,CUP-1,1.75,12\n", // codes and sizes
		"name,price,stock,notes\nTea,2.50,7,good\nMug,3.25,1,new\nPan,4.99,3,on sale\nCup,1.75,9,5\nBowl,6.10,2,7\n", // two of five numbers is no exception
		"name,price,stock\n" + strings.Repeat("Tea,2.50,7\n", 20) + strings.Repeat("Mug,3,1\n", 3),                   // three whole of twenty-three
		"Handle,Title,Variant Price,Variant Inventory Qty,Tags\ntea,Tea,2.50,7,a\nmug,Mug,3.25,1,b\npan,Pan,4,3,c\ncup,Cup,1.75,9,5\n",
	} {
		if got := doubted(t, src); len(got) != 0 {
			t.Errorf("%.60q: %q", src, got)
		}
	}
	rows := []sheetimport.Row{
		{Line: 1, Cells: []string{"Name", "Price", "Notes"}},
		{Line: 2, Cells: []string{"Tea", "2.50", "good"}}, {Line: 3, Cells: []string{"Mug", "3.25", "new"}},
		{Line: 4, Cells: []string{"Pan", "4.99", "sale"}}, {Line: 5, Cells: []string{"TV", "2", "5"}},
	}
	if r, _ := readImport(rows, ImportMapping{}); len(r.table.doubts) != 0 {
		t.Errorf("a workbook's cells can't move: %v", r.table.doubts)
	}
}

// A price or cost far from the product's in the catalog is pointed out when
// the import doesn't change it; a change is already shown in bold. Many such
// rows are one note, not a list.
func TestImportComparesWithTheCatalog(t *testing.T) {
	tv := domain.Product{ID: 7, WorkspaceID: 1, Name: "TV", SKU: "TV-1", Price: 2.99, Cost: 1.80}
	mug := domain.Product{ID: 8, WorkspaceID: 1, Name: "Mug", SKU: "MUG-1", Price: 3.25}
	got := doubted(t, "name,sku,price,stock\nTV,TV-1,2,99\nMug,MUG-1,3.25,1\n", tv, mug)
	if len(got) != 1 || !strings.HasPrefix(got[0], "02: skip: Its price here is 2.00, far from 2.99 for TV in your catalog") {
		t.Errorf("%q", got)
	}
	// Found by name, with no code.
	if got := doubted(t, "name,price\nTV,29.90\nTea,2.50\n", tv); len(got) != 1 || !strings.Contains(got[0], "29.90, far from 2.99") {
		t.Errorf("by name: %q", got)
	}
	if got := doubted(t, "name,sku,price,cost\nTV,TV-1,2.99,18.00\n", tv); len(got) != 1 || !strings.Contains(got[0], "Its cost here is 18.00") {
		t.Errorf("cost: %q", got)
	}
	// Changing it: the change is shown instead.
	r, _ := reading(t, "name,sku,price\nTV,TV-1,2\n", ImportMapping{})
	r.table.update = map[string]bool{"price": true}
	plan, err := NewProductService(&fakeProductRepo{created: []domain.Product{tv}}).planTable(context.Background(), 1, r.table)
	if err != nil || plan.Rows[0].Outcome != ImportUpdate || plan.Rows[0].Doubt != "" {
		t.Errorf("%+v %v", plan.Rows, err)
	}
	// Close enough, and many far: one note.
	if got := doubted(t, "name,sku,price\nTV,TV-1,3.49\n", tv); len(got) != 0 {
		t.Errorf("close: %q", got)
	}
	var catalog []domain.Product
	var b strings.Builder
	b.WriteString("name,price\n")
	for i := range 10 {
		catalog = append(catalog, domain.Product{ID: i + 1, WorkspaceID: 1, Name: "P" + two(i), Price: 10})
		b.WriteString("P" + two(i) + ",30\n")
	}
	r, _ = reading(t, b.String(), ImportMapping{})
	plan, err = NewProductService(&fakeProductRepo{created: catalog}).planTable(context.Background(), 1, r.table)
	if err != nil || slices.ContainsFunc(plan.Rows, func(r ImportRow) bool { return r.Doubt != "" }) ||
		!slices.ContainsFunc(plan.Notes, func(n string) bool {
			return strings.HasPrefix(n, "10 of the 10 products you already have are priced in your file far from your catalog: by 30% or more")
		}) {
		t.Errorf("%q %v", plan.Notes, err)
	}
}

// A spreadsheet saved as CSV writes 3.00 as 3: a large file with a few
// percent of whole prices, and a column of words with the odd number, gets
// a line each in its notes and a handful of rows pointed out, not one per
// whole price. A row that breaks both patterns, as a split price does, is
// still pointed out (review of #1776).
func TestImportWholePricesInALargeFileAreOneNote(t *testing.T) {
	var b strings.Builder
	b.WriteString("name,price,stock,notes\n")
	for i := 1; i <= 1200; i++ {
		price, notes := "1.99", "shelf "+two(i%7)
		if i%15 == 0 {
			price = "3"
		}
		if i%37 == 0 {
			notes = "12"
		}
		b.WriteString("Product " + strings.Repeat("x", i%5) + two(i/100) + two(i) + "," + price + ",4," + notes + "\n")
	}
	b.WriteString("TV,2,99,5\n") // line 1202
	got := doubted(t, b.String())
	if len(got) > 5 || !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "02: create: Its price, 2, has no cents") }) {
		t.Errorf("%d rows pointed out, want a handful with the split TV row (line 1202): %q", len(got), got)
	}
	r, _ := reading(t, b.String(), ImportMapping{})
	var whole, words bool
	for _, n := range r.table.notes {
		whole = whole || strings.HasPrefix(n, "81 prices in your file have no cents, though most have them, for example on lines 16, 31 and 46.")
		words = words || strings.HasPrefix(n, "33 rows have a number in “notes”, where most rows have words, for example on lines 38, 75 and 112.")
	}
	if !whole || !words {
		t.Errorf("the notes: %q", r.table.notes)
	}
}
