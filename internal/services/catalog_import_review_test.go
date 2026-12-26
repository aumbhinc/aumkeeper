package services

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"
)

// What the review of #1395 found: lists that were read right before must
// not be read wrong because of a guess.

// planOf reads rows with m, against a catalog, as "name|variant|sku|barcode|
// price|stock" or "- " and the reason.
func planOf(t *testing.T, rows []sheetimport.Row, m ImportMapping, catalog ...domain.Product) (importReading, []string, string) {
	t.Helper()
	r, ok := readImport(rows, m)
	if !ok {
		t.Fatalf("no name: %s", r.broken)
	}
	plan, err := NewProductService(&fakeProductRepo{created: catalog}).planTable(context.Background(), 1, r.table)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, row := range plan.Rows {
		p := row.product
		if row.Outcome != ImportCreate {
			out = append(out, "- "+row.Reason)
			continue
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%v|%d", p.Name, p.Variant, p.SKU, strings.Join(p.Barcodes, " "), p.Price, p.StockQuantity))
	}
	return r, out, strings.Join(plan.Notes, "|")
}

func csvRows(t *testing.T, src string) []sheetimport.Row {
	t.Helper()
	sheets, err := sheetimport.Read([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return sheets[0].Rows
}

// sameRows compares rows, a want of "- text" being how a reason starts.
func sameRows(got, want []string) bool {
	return slices.EqualFunc(got, want, func(g, w string) bool { return g == w || strings.HasPrefix(w, "- ") && strings.HasPrefix(g, w) })
}

func TestImportKeepsTheOwnersPrice(t *testing.T) {
	for _, c := range []struct {
		src, want, note string
	}{
		{"Name,UPC,Pack Size,Price,MSRP,Qty On Hand\nCola,041259001912,12 oz,1.79,2.49,8\n", "Cola|||041259001912|1.79|8", "Selling price is read from Price"},
		{"Name,Case Pack,Price,Retail Price,Stock\nCola,24,1.79,2.49,8\n", "Cola||||1.79|8", "Selling price is read from Price"},
		{"Name,Case Pack,Price,Retail Price,In Stock\nCola,24,1.79,2.49,\n", "Cola||||1.79|0", "Selling price is read from Price"},
		{"Name,Case Pack,Price,Retail Price\nCola,24,1.79,2.49\n", "- Your list has both Price and Retail Price", "choose the one your customers pay"},
		{"Name,Price,MSRP\nCola,1.79,2.49\n", "Cola||||1.79|0", "Selling price is read from Price"},
		{"Name,Pack,Cost,SRP\nCola,24,1,2.49\n", "Cola||||2.49|0", "Selling price is read from SRP"},
	} {
		if _, got, notes := planOf(t, csvRows(t, c.src), ImportMapping{}); !sameRows(got, []string{c.want}) || !strings.Contains(notes, c.note) {
			t.Errorf("%q: %q, notes %q", c.src, got, notes)
		}
	}
}

func TestImportDoesNotDropProductsThatShareNameAndSize(t *testing.T) {
	for src, want := range map[string][]string{
		"Name,Brand,Size,SKU,Price\nRolling papers,RAW,King,1,2\nRolling papers,OCB,King,2,2\nRolling papers,RAW,1 1/4,3,2\n": {
			"Rolling papers||1||2|0", "Rolling papers||2||2|0", "Rolling papers||3||2|0"},
		"Name,Flavor,Nicotine,SKU,Price\nJuice,Mint,3mg,1,9\nJuice,Mint,6mg,2,9\nJuice,Berry,3mg,3,9\n": {
			"Juice||1||9|0", "Juice||2||9|0", "Juice||3||9|0"},
	} {
		if _, got, notes := planOf(t, csvRows(t, src), ImportMapping{}); !sameRows(got, want) || !strings.Contains(notes, "Rows 2 and 3 have the same name") {
			t.Errorf("%q, notes %q", got, notes)
		}
	}
	_, got, _ := planOf(t, csvRows(t, "Product,Variant,SKU,Price\nPapers,King,1,2\nPapers,King,2,2\n"), ImportMapping{})
	if len(got) != 2 || !strings.HasPrefix(got[1], "- “Papers” in “King” is already in your catalog or earlier in this file") {
		t.Errorf("%q", got)
	}
}

func TestImportTakesOnlyOwnStockForStock(t *testing.T) {
	for head, stock := range map[string]bool{
		"Min Qty On Hand": false, "Minimum Quantity on Hand": false, "Max Qty on Hand": false, "Par Qty On Hand": false, "Reorder Qty On Hand": false, "Re-order Qty On Hand": false,
		"Warehouse Qty on Hand": false, "Vendor Qty On Hand": false, "Vendor's Qty On Hand": false, "Supplier Quantity on Hand": false, "Distributor_Qty_On_Hand": false,
		"Main St Quantity on Hand": true,
	} {
		_, got, notes := planOf(t, csvRows(t, "Name,Price,"+head+"\nCola,2,8\n"), ImportMapping{})
		want := "Cola||||2|0"
		if stock {
			want = "Cola||||2|8"
		}
		if !sameRows(got, []string{want}) || stock != strings.Contains(notes, "Stock on hand is read from "+head) {
			t.Errorf("%s: %q, notes %q", head, got, notes)
		}
	}
}

func TestImportRefusesDatesInEveryKindOfFile(t *testing.T) {
	const why = "- The spreadsheet turned a name, code or size in this row into a date ("
	row := func(line int, numbers int, cells ...string) sheetimport.Row {
		r := sheetimport.Row{Line: line, Cells: cells, Numbers: make([]bool, len(cells))}
		if numbers > 0 {
			r.Numbers[numbers] = true
		}
		return r
	}
	for name, c := range map[string]struct {
		rows []sheetimport.Row
		want []string
	}{
		"CSV size": {csvRows(t, "Name,Size,SKU,Price\nBolt,4-Mar,1,2\nBolt,L,2,2\n"), []string{why + "4-Mar)", "Bolt|L|2||2|0"}},
		"CSV SKU":  {csvRows(t, "Name,SKU,Price\nBolt,Mar-10,2\n"), []string{why + "Mar-10). In your original list, format that column as Text, type the value again and save the list as an Excel file (.xlsx)."}},
		"the way out": {[]sheetimport.Row{row(1, 0, "Name", "SKU", "Price"), row(2, 2, "Bolt", "Mar-10", "2")},
			[]string{"Bolt||MAR-10||2|0"}},
		"second option": {[]sheetimport.Row{row(1, 0, "Name", "Color", "Size", "SKU", "Price"), row(2, 2, "Bolt", "Red", "2026-03-04", "1", "2"), row(3, 0, "Bolt", "Red", "L", "2", "2")},
			[]string{why, "Bolt|Red / L|2||2|0"}},
		"Shopify size": {[]sheetimport.Row{row(1, 0, "Handle", "Title", "Option1 Name", "Option1 Value", "Variant SKU", "Variant Price"), row(2, 3, "b", "Bolt", "Size", "2026-03-04", "1", "2"), row(3, 0, "b", "", "", "L", "2", "2")},
			[]string{why, "Bolt|L|2||2|0"}},
		"Shopify SKU": {[]sheetimport.Row{row(1, 0, "Handle", "Title", "Variant SKU", "Variant Price"), row(2, 2, "b", "Bolt", "2026-03-04", "2")}, []string{why}},
		"Square size": {[]sheetimport.Row{row(1, 0, "Token", "Item Name", "Variation Name", "SKU", "Price"), row(2, 2, "t", "Bolt", "2026-03-04", "1", "2")}, []string{why}},
		"Square SKU":  {csvRows(t, "Token,Item Name,Variation Name,SKU,Price\nt,Bolt,Regular,4-Mar,2\n"), []string{why}},
	} {
		if _, got, _ := planOf(t, c.rows, ImportMapping{}); !sameRows(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestImportFindsProductsWhateverTheZeros(t *testing.T) {
	cola := domain.Product{ID: 1, WorkspaceID: 1, Name: "Cola", SKU: "123", Barcodes: []string{"0012000001291"}}
	for src, want := range map[string]string{
		"Name,UPC,Price\nCola 20oz,012000001291,2\n":   "- Barcode is already used by Cola",
		"Name,UPC,Price\nCola 20oz,12000001291,2\n":    "- Barcode is already used by Cola",
		"Name,UPC,Price\nCola 20oz,00012000001291,2\n": "- Barcode is already used by Cola",
		"Name,SKU,Price\nCola,00123,2\n":               "- This looks like the product you already have with SKU 123: only the zeros in front differ",
		"Name,SKU,Price\nGum,00123,2\n":                "Gum||00123||2|0",
	} {
		_, got, notes := planOf(t, csvRows(t, src), ImportMapping{}, cola)
		if !sameRows(got, []string{want}) {
			t.Errorf("%q: %q", src, got)
		}
		if strings.HasPrefix(want, "Gum") && !strings.Contains(notes, "such as 00123 in row 2 and 123") {
			t.Errorf("notes %q", notes)
		}
	}
	_, got, _ := planOf(t, csvRows(t, "Name,UPC,Price\nA,12000001291,2\nB,0012000001291,2\nC,0042,2\nD,42,2\n"), ImportMapping{})
	if !sameRows(got, []string{"A|||12000001291|2|0", "- Barcode repeats an earlier row", "C|||0042|2|0", "D|||42|2|0"}) {
		t.Errorf("in the file: %q", got)
	}
	// A size of something that is in the catalog without one.
	if _, got, _ = planOf(t, csvRows(t, "Dish,Size,Price\nCola,S,2\nCola,L,3\n"), ImportMapping{}, cola); !strings.HasPrefix(got[0], "- You already have “Cola” without “S”") {
		t.Errorf("%q", got)
	}
}

// Choosing again what the page shows gives the same products.
func TestImportMappingShownIsTheMappingRead(t *testing.T) {
	for _, src := range []string{
		"Menu Item,Small,Large\nPizza,11,16\n",
		"Name,Case Pack,Price,Retail Price\nCola,24,1.79,2.49\n",
		"name,variant_option_one_value,variant_option_two_value,sku,supply_price,retail_price,inventory_Main\nSock,S,Red,1,1,2,3\nSock,S,Blue,2,1,2,3\n",
		"Name,Count,Cost,SRP\nBelts,24,1,2\n",
		"Description,UPC,Active,Price\nTea,41000001000,y,2\nMug,41037001134,n,2\n",
	} {
		rows := csvRows(t, src)
		auto, got, _ := planOf(t, rows, ImportMapping{})
		_, again, _ := planOf(t, rows, ImportMapping{Custom: true, Columns: maps.Clone(auto.mapping.Columns)})
		if !slices.Equal(got, again) {
			t.Errorf("%q:\nshown  %q\nchosen %q", src, got, again)
		}
	}
}

func TestImportNotesCountOnlyWhatIsAdded(t *testing.T) {
	_, _, notes := planOf(t, csvRows(t, "Handle,Title,Variant SKU,Variant Price,Status\na,A,1,2,draft\nb,B,1,2,draft\nc,C,3,x,draft\n"), ImportMapping{})
	if !strings.Contains(notes, "1 product comes in as a draft") {
		t.Errorf("notes %q", notes)
	}
}

// One long heading, or thousands of amounts in a row of columns, takes no
// longer than other files of its size.
func TestImportOfHostileListIsQuick(t *testing.T) {
	long, wide := strings.Repeat("pric cos ", 22_000), strings.Repeat("price ,", 199)
	files := map[string]string{
		"heading":        "Name,SKU," + long + "\n" + strings.Repeat("Tea,,a\n", 2000),
		"vendor heading": "Token,Item Name,Variation Name,SKU," + long + "\n" + strings.Repeat("a,Tea,Regular,,\n", 2000),
		"split amounts":  "Handle,Title,Variant Price," + wide + "x\n" + strings.Repeat("a,Tea,1"+strings.Repeat(",1,250.00", 100)+"\n", 5000),
	}
	for name, src := range files {
		start := time.Now()
		sheets, err := sheetimport.Read([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		sheet, _ := chooseSheet(sheets)
		readImport(sheet.Rows, ImportMapping{})
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%s: %v", name, took)
		} else {
			t.Logf("%s: %v for %d KB", name, took, len(src)>>10)
		}
	}
}

func TestProductImportUpdateAndWorkerChecks(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	q := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(q))
	s := NewProductImports(repository.NewProductImportRepository(q), products)
	upload := func(src string) domain.ProductImport {
		t.Helper()
		id, err := s.Upload(ctx, ws, domain.User{Email: "o@example.com"}, "list.csv", strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		return getImport(t, ctx, s, ws, id)
	}
	// Update with nothing changed, as the page sends it.
	i := upload("Menu Item,Category,Small,Large\nPizza,Food,11,16\n")
	before, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetColumns(ctx, ws, i.ID, ImportMapping{Custom: true, Columns: maps.Clone(before.Mapping.Columns)}); err != nil {
		t.Fatal(err)
	}
	if now := getImport(t, ctx, s, ws, i.ID); now.Revision != i.Revision || string(now.Mapping) != string(i.Mapping) {
		t.Errorf("revision %d to %d, %s", i.Revision, now.Revision, now.Mapping)
	}
	// Another column is changed: still nothing at 0.
	if err := s.SetColumns(ctx, ws, i.ID, ImportMapping{Custom: true, Columns: map[string]int{"name": 0}}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Review(ctx, getImport(t, ctx, s, ws, i.ID)); err != nil || r.Create != 0 {
		t.Errorf("%d to add, %v", r.Create, err)
	}

	// The product is added by hand, with zeros in front, after the check.
	i = upload("Name,UPC,Price\nCola,012000001291,2\n")
	r, err := s.Review(ctx, i)
	if err != nil || r.Create != 1 {
		t.Fatalf("%d to add, %v", r.Create, err)
	}
	if _, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, Name: "Cola by hand", Barcodes: []string{"0012000001291"}}); err != nil {
		t.Fatal(err)
	}
	row, err := s.addRow(ctx, i, 0, r.Rows[0], nil)
	if err != nil || row.Outcome != domain.ImportRowSkipped || !strings.Contains(row.Reason, "already used by Cola by hand") {
		t.Errorf("%+v %v", row, err)
	}
	if r, err = s.Review(ctx, i); err != nil || r.Create != 0 {
		t.Errorf("checked again: %d to add, %v", r.Create, err)
	}

	// Two workers overlap on one import: the second finds the product the
	// first just saved, and says it was added, not that its barcode is taken.
	i = upload("Name,UPC,Price\nTonic,012000001307,2\n")
	if r, err = s.Review(ctx, i); err != nil || r.Create != 1 {
		t.Fatalf("%d to add, %v", r.Create, err)
	}
	first, err := s.addRow(ctx, i, 0, r.Rows[0], nil)
	if err != nil || first.Outcome != domain.ImportRowCreated {
		t.Fatalf("%+v %v", first, err)
	}
	if again, err := s.addRow(ctx, i, 0, r.Rows[0], nil); err != nil || again.Outcome != domain.ImportRowCreated || again.ProductID != first.ProductID {
		t.Errorf("the same row again: %+v %v, want product %d", again, err, first.ProductID)
	}
}
