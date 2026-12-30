package services

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

func countTestProducts() []domain.CountProduct {
	return []domain.CountProduct{
		{ID: 1, Name: "Cola 12oz", SKU: "COLA", Unit: "can", Active: true, Stock: 50,
			Codes: []domain.CountCode{{Code: "012000001291"}, {Code: "10012000001298", PackID: 9}, {Code: "COLA6", PackID: 8}, {Code: "OLDPACK", PackID: 99}}, Packs: []domain.CountPack{{ID: 8, Name: "6-pack", Units: 6}, {ID: 9, Name: "Case of 24", Units: 24}}},
		{ID: 2, Name: "Chips", SKU: "00123", Unit: "each", Active: true, Stock: 5},
		{ID: 3, Name: "Juice", SKU: "J-1", Active: true, Stock: 3},
		{ID: 4, Name: "Juice", SKU: "J-2", Active: true, Stock: 4},
		{ID: 8, Name: "Soda", SKU: "777", Active: true},
		{ID: 9, Name: "Mints", SKU: "00777", Active: true},
		{ID: 10, Name: "Dash", SKU: "-D1", Active: true},
		{ID: 12, Name: "Pizza", SKU: "PIZZA", Active: true, MadeToOrder: true},
		{ID: 13, Name: "Tea", SKU: "55500011", Active: true, Codes: []domain.CountCode{{Code: "055500011", PackID: 13}}, Packs: []domain.CountPack{{ID: 13, Name: "6-pack", Units: 6}}},
		{ID: 14, Name: "Coffee", SKU: "066600012", Active: true, Codes: []domain.CountCode{{Code: "66600012", PackID: 14}}, Packs: []domain.CountPack{{ID: 14, Name: "6-pack", Units: 6}}},
		{ID: 15, Name: "Mint tea", SKU: "1234565", Active: true, Codes: []domain.CountCode{{Code: "01234565", PackID: 15}}, Packs: []domain.CountPack{{ID: 15, Name: "6-pack", Units: 6}}},
		{ID: 16, Name: "Green tea", SKU: "GT", Active: true, Codes: []domain.CountCode{{Code: "08765432", PackID: 16}, {Code: "08901"}}, Packs: []domain.CountPack{{ID: 16, Name: "6-pack", Units: 6}}},
		{ID: 17, Name: "Black tea", SKU: "4567", Active: true, Codes: []domain.CountCode{{Code: "04567", PackID: 17}}, Packs: []domain.CountPack{{ID: 17, Name: "6-pack", Units: 6}}},
		{ID: 5, Name: "Old gum", SKU: "GUM", Stock: 2},
		{ID: 6, Name: "New soap", SKU: "SOAP", Active: true, NotCounted: true},
		{ID: 7, Name: "Water", SKU: "W", Active: true, Stock: 1, Codes: []domain.CountCode{{Code: "W24", PackID: 12}}, Packs: []domain.CountPack{{ID: 11, Name: "Case of 12", Units: 12}, {ID: 12, Name: "Case of 24", Units: 24}}},
	}
}

// Each file becomes exactly these numbers, and what is left out says why.
func TestPlanCountFile(t *testing.T) {
	count, adjust := CountFileOptions{Kind: domain.CountShelf}, CountFileOptions{Kind: domain.CountAdjustment}
	together := CountFileOptions{Kind: domain.CountShelf, AddRepeats: true}
	for _, c := range []struct {
		name  string
		o     CountFileOptions
		file  string
		want  map[int]int
		blank int
		why   []string // part of each line left out, in order
	}{
		{"by barcode, SKU and name", count, "Barcode,SKU,Product,Counted\n012000001291,,,40\n,j-1,,3\n,,chips,7", map[int]int{1: 40, 3: 3, 2: 7}, 0, nil},
		{"zero is a count and blank is not", count, "SKU,Counted\nCOLA,0\nJ-1,\nJ-2, ", map[int]int{1: 0}, 2, nil},
		{"zeros a spreadsheet dropped from a barcode", count, "UPC,Qty\n12000001291,5", map[int]int{1: 5}, 0, nil},
		{"zeros dropped from a SKU need the name", count, "SKU,Product,Count\n123,Chips,5\n123,,5", map[int]int{2: 5}, 0, []string{"zeros in front"}},
		{"a barcode Excel shortened", count, "Barcode,SKU,Counted\n1.2E+10,COLA,5\n1.2E+10,,6", map[int]int{1: 5}, 0, []string{"Excel shortened"}},
		{"not a product, and a name two have", count, "Product,Counted\nMystery,4\nJuice,4", map[int]int{}, 0, []string{"Not in your products", "2 products have this name"}},
		{"an unknown code with a known name", count, "SKU,Product,Counted\nX9,Chips,4", map[int]int{2: 4}, 0, nil},
		{"codes of two products", count, "Barcode,SKU,Counted\n012000001291,J-1,4", map[int]int{}, 0, []string{"two products"}},
		{"not active", count, "SKU,Counted\nGUM,4", map[int]int{}, 0, []string{"isn't active"}},
		{"not whole, negative, words", count, "SKU,Counted\nCOLA,1.5\nJ-1,-2\nJ-2,ten\nW,\"3,00\"", map[int]int{}, 0, []string{"whole number", "below 0", "whole number", "whole number"}},
		{"12.0 and 1,200", count, "SKU,Counted\nCOLA,12.0\nJ-1,\"1,200\"", map[int]int{1: 12, 3: 1200}, 0, nil},
		{"the same product twice", count, "SKU,Counted\nCOLA,5\nJ-1,1\ncola,5", map[int]int{3: 1}, 0, []string{"lines 2, 4", "lines 2, 4"}},
		{"the same product in two places", together, "SKU,Counted\nCOLA,5\nJ-1,1\ncola,5", map[int]int{1: 10, 3: 1}, 0, nil},
		{"a case barcode counts cases", count, "Barcode,Counted\n10012000001298,2", map[int]int{1: 48}, 0, nil},
		{"packs by name", together, "SKU,Counted,Counted in\nCOLA,2,case\nCOLA,1,6-Pack\nCOLA,3,can\nCOLA,1,", map[int]int{1: 58}, 0, nil},
		{"packs that can't be known", count, "SKU,Counted,Unit\nJ-1,2,case\nW,2,case\nCOLA,1,pallet", map[int]int{}, 0, []string{"no packs", "more than one thing", "isn't a pack"}},
		{"a case barcode that says each", count, "Barcode,Counted,Unit\n10012000001298,2,each", map[int]int{}, 0, []string{"The code is for Case of 24"}},
		{"cases and loose units", count, "SKU,Cases,Loose units\nCOLA,2,3\nJ-1,0,4\nJ-2,,5\nW,,", map[int]int{1: 51, 3: 4}, 1, []string{"Write 0"}},
		{"counted wins over on hand", count, "SKU,On hand,Counted\nCOLA,50,48", map[int]int{1: 48}, 0, nil},
		{"title rows above", count, "Friday count\n\nSKU,Counted\nCOLA,48", map[int]int{1: 48}, 0, nil},
		{"SKUs that differ by zeros need the name", together, "SKU,Product,Counted\n777,Mints,7\n777,Soda,2\n777,,9\n00777,,9", map[int]int{9: 7, 8: 2}, 0, []string{"differ only by zeros", "differ only by zeros"}},
		{"a SKU our own sheet protects", count, "SKU,Counted\n'-D1,3", map[int]int{10: 3}, 0, nil},
		{"two minuses", adjust, "SKU,Change\nCOLA,(-5)\nJ-2,(5", map[int]int{}, 0, []string{"whole number", "whole number"}},
		{"two signs", adjust, "SKU,Change\nCOLA,+-3\nJ-1,++3\nJ-2,-+3\nW,+−1\n00123,+ -1", map[int]int{}, 0, []string{"whole number", "whole number", "whole number", "whole number", "whole number"}},
		{"a sign inside brackets", adjust, "SKU,Change\nCOLA,( -3 )\nJ-1,( +3)\nJ-2,( 3 )", map[int]int{4: -3}, 0, []string{"whole number", "whole number"}},
		{"loose units are never packs", count, "Barcode,SKU,Loose units\n10012000001298,,2\n,COLA,3", map[int]int{1: 3}, 0, []string{"counts loose units"}},
		{"loose units with a pack named", count, "SKU,Loose units,Unit\nCOLA,2,case\nJ-1,2,each", map[int]int{3: 2}, 0, []string{"counts loose units"}},
		{"a SKU that is also a pack's barcode without its zero", count, "Barcode,Counted\n55500011,2", map[int]int{}, 0, []string{"a single unit or a pack"}},
		{"the same in a column for either", count, "Code,Counted\n55500011,2\nCOLA,3", map[int]int{1: 3}, 0, []string{"a single unit or a pack"}},
		{"a pack's barcode that is also a SKU without its zero", count, "Code,Counted\n66600012,2", map[int]int{}, 0, []string{"a single unit or a pack"}},
		{"the same named SKU or barcode", count, "SKU or barcode,Counted\n66600012,2", map[int]int{}, 0, []string{"a single unit or a pack"}},
		{"the same as a barcode", count, "Barcode,Counted\n66600012,2", map[int]int{14: 12}, 0, nil},
		{"a barcode that lost its zero and is seven digits", count, "Barcode,Code,Counted\n1234565,,2\n,1234565,2\n8765432,,3", map[int]int{16: 18}, 0, []string{"a single unit or a pack", "a single unit or a pack"}},
		{"the seven digits as a SKU, and the barcode in full", count, "SKU,Barcode,Counted\n1234565,,2", map[int]int{15: 2}, 0, nil},
		{"the barcode in full", count, "Barcode,Counted\n01234565,2", map[int]int{15: 12}, 0, nil},
		{"short codes that lost their zeros", count, "Barcode,Code,Counted\n,4567,2\n8901,,2", map[int]int{}, 0, []string{"a single unit or a pack", "Write the code in full"}},
		{"the same as a SKU", count, "SKU,Counted\n55500011,2", map[int]int{13: 2}, 0, nil},
		{"the code says which case", count, "Barcode,SKU,Cases,Loose units\n10012000001298,,2,1\nW24,,1,0\n,W,1,0", map[int]int{1: 49, 7: 24}, 0, []string{"more than one thing"}},
		{"a code of another pack, or an old one, in cases", count, "Barcode,Cases,Loose units\nCOLA6,2,0\nCOLA6,0,3\nOLDPACK,2,0", map[int]int{}, 0, []string{"code is for 6-pack", "code is for 6-pack", "no longer used"}},
		{"made to order keeps no stock", count, "SKU,Counted\nPIZZA,4\nCOLA,5", map[int]int{1: 5}, 0, []string{"made to order"}},
		{"add and take away", adjust, "SKU,Change\nCOLA,+5\nJ-1,-3\nJ-2,(2)\nCHIPS,1\n00123,−1", map[int]int{1: 5, 3: -3, 4: -2, 2: -1}, 0, []string{"Not in your products"}},
		{"take away too much, or add to the unknown", adjust, "SKU,Change\nJ-1,-4\nSOAP,5\nCOLA,0", map[int]int{}, 0, []string{"Only 3 in stock", "Nobody has counted"}},
	} {
		sheets, err := sheetimport.Read([]byte(c.file))
		if err != nil {
			t.Fatal(c.name, err)
		}
		got, err := PlanCountFile(sheets, countTestProducts(), c.o)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !maps.Equal(got.Numbers, c.want) || got.LeftOut.Blank != c.blank {
			t.Errorf("%s: %v with %d blank, want %v with %d", c.name, got.Numbers, got.LeftOut.Blank, c.want, c.blank)
		}
		if len(got.LeftOut.Rows) != len(c.why) {
			t.Errorf("%s: left out %+v, want %d", c.name, got.LeftOut.Rows, len(c.why))
			continue
		}
		for i, r := range got.LeftOut.Rows {
			if !strings.Contains(r.Why, c.why[i]) || r.Line == 0 {
				t.Errorf("%s: line %d says %q, want %q", c.name, r.Line, r.Why, c.why[i])
			}
		}
	}

	// Files that can't be used as a whole.
	for file, c := range map[string]struct {
		o    CountFileOptions
		want string
	}{
		"COLA,5\nJ-1,3":                    {count, "first row has to name"},
		"SKU,Price\nCOLA,5":                {count, "first row has to name"},
		"SKU,Product,Price\nCOLA,Cola,5":   {count, "No column has the numbers"},
		"SKU,Change\nCOLA,5":               {count, "choose \"Changes to add or take away\""},
		"SKU,Counted\nCOLA,5":              {adjust, "how much to add or take away"},
		"SKU,Cases,Quantity\nCOLA,5,2":     {count, "isn't clear"},
		"SKU,Item code,Counted\nCOLA,X,5":  {count, "Two columns"},
		"Product,Counted\nSoup, large,5,6": {count, "more values than"},
	} {
		sheets, err := sheetimport.Read([]byte(file))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := PlanCountFile(sheets, countTestProducts(), c.o); !errors.Is(err, ErrCountFile) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", file, err, c.want)
		}
	}
}

// One product's barcode is another one's SKU: the column decides, and a
// column that doesn't say leaves the line out.
func TestCountFileKeepsCodesApart(t *testing.T) {
	products := []domain.CountProduct{
		{ID: 1, Name: "Beans", SKU: "40001234", Active: true},
		{ID: 2, Name: "Rice", SKU: "RICE", Active: true, Codes: []domain.CountCode{{Code: "40001234"}, {Code: "RICE-OLD", SKU: true}}},
		{ID: 3, Name: "Salt", SKU: "00012345678", Active: true},
		{ID: 4, Name: "Tea", SKU: "TEA", Active: true, Codes: []domain.CountCode{{Code: "0012345678"}}},
		{ID: 5, Name: "Oats", SKU: "55500011", Active: true},
		{ID: 6, Name: "Milk", SKU: "MILK", Active: true, Codes: []domain.CountCode{{Code: "055500011"}, {Code: "66600022"}}},
		{ID: 7, Name: "Eggs", SKU: "EGGS", Active: true, Codes: []domain.CountCode{{Code: "EGGS", PackID: 1}}, Packs: []domain.CountPack{{ID: 1, Name: "Case", Units: 12}}},
	}
	for _, c := range []struct {
		column, code string
		want         int // product ID, or 0 when left out
		units        int
		why          string
	}{
		{"Barcode", "40001234", 2, 1, ""},
		{"SKU", "40001234", 1, 1, ""},
		{"SKU or barcode", "40001234", 0, 0, "Beans or Rice"},
		{"SKU", "rice-old", 2, 1, ""},
		// Used as the other kind when nothing else could be meant.
		{"SKU", "66600022", 6, 1, ""},
		{"Barcode", "RICE", 2, 1, ""},
		{"SKU or barcode", "66600022", 6, 1, ""},
		// The zeros in front were dropped from one of them.
		{"Barcode", "12345678", 4, 1, ""},
		{"SKU", "12345678", 0, 0, "Tea or Salt"},
		{"Barcode", "55500011", 0, 0, "Oats or Milk"},
		// The same product, but one or a case of it.
		{"SKU", "EGGS", 7, 1, ""},
		{"Barcode", "EGGS", 7, 12, ""},
		{"SKU or barcode", "EGGS", 0, 0, "a single unit or a pack of Eggs"},
	} {
		sheets, err := sheetimport.Read([]byte(c.column + ",Counted\n" + c.code + ",2\n"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := PlanCountFile(sheets, products, CountFileOptions{Kind: domain.CountShelf})
		if err != nil {
			t.Errorf("%s %s: %v", c.column, c.code, err)
			continue
		}
		if c.want == 0 {
			if len(got.Numbers) != 0 || len(got.LeftOut.Rows) != 1 || !strings.Contains(got.LeftOut.Rows[0].Why, c.why) {
				t.Errorf("%s %s: %v, left out %+v, want %q", c.column, c.code, got.Numbers, got.LeftOut.Rows, c.why)
			}
		} else if !maps.Equal(got.Numbers, map[int]int{c.want: 2 * c.units}) {
			t.Errorf("%s %s: %v %+v, want product %d", c.column, c.code, got.Numbers, got.LeftOut.Rows, c.want)
		}
	}
}

// 10,000 products match in far less time than a page may take.
func TestPlanCountFileLarge(t *testing.T) {
	products := make([]domain.CountProduct, 10_000)
	var b strings.Builder
	b.WriteString("Barcode,Counted\n")
	for i := range products {
		code := fmt.Sprintf("%012d", 700000000000+i)
		products[i] = domain.CountProduct{ID: i + 1, Name: fmt.Sprintf("Product %d", i), SKU: fmt.Sprintf("P%05d", i), Active: true, Codes: []domain.CountCode{{Code: code}}}
		fmt.Fprintf(&b, "%s,%d\n", code, i%50)
	}
	start := time.Now()
	sheets, err := sheetimport.Read([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := PlanCountFile(sheets, products, CountFileOptions{Kind: domain.CountShelf})
	if err != nil || len(got.Numbers) != 10_000 || len(got.LeftOut.Rows) != 0 {
		t.Fatalf("%d matched, %d left out: %v", len(got.Numbers), len(got.LeftOut.Rows), err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

// A name that isn't the code's product is pointed out, not passed over.
func TestCountFileOtherName(t *testing.T) {
	sheets, err := sheetimport.Read([]byte("SKU,Product,Counted\nCOLA,Pepsi,7"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := PlanCountFile(sheets, countTestProducts(), CountFileOptions{Kind: domain.CountShelf})
	if err != nil || got.Numbers[1] != 7 || len(got.LeftOut.Notes) != 1 || !strings.Contains(got.LeftOut.Notes[0], "line 2, Pepsi, counted as Cola 12oz") {
		t.Errorf("%+v %v", got, err)
	}
}
