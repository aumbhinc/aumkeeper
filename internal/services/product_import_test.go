package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"

	"github.com/jackc/pgx/v5/pgxpool"
)

func reading(t *testing.T, src string, m ImportMapping) (importReading, bool) {
	t.Helper()
	sheets, err := sheetimport.Read([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	sheet, _ := chooseSheet(sheets)
	return readImport(sheet.Rows, m)
}

func (r importReading) cell(row int, field string) string {
	return r.table.body[row][r.table.cols[field]]
}

// A register's workbook: titles above the headings, its own column names,
// barcodes that lost their first zero, stock below zero.
func TestReadRegisterWorkbook(t *testing.T) {
	src, err := os.ReadFile("testdata/import/register_items.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	r, ok := reading(t, string(src), ImportMapping{})
	if !ok {
		t.Fatalf("no product name found: %+v", r.mapping)
	}
	want := map[string]string{"name": "Cola 20 oz", "sku": "1001", "barcode": "012000001291", "category": "Drinks", "price": "2.2900", "cost": "1.1000", "stock": "48", "specifications": "Supplier: River Bottling"}
	for f, v := range want {
		if got := r.cell(0, f); got != v {
			t.Errorf("%s = %q, want %q", f, got, v)
		}
	}
	if r.table.lines[0] != 5 {
		t.Errorf("first product is on row %d of the sheet, want 5", r.table.lines[0])
	}
	if got := r.cell(1, "stock"); got != "" {
		t.Errorf("stock of -3 = %q, want blank: 0 for a new product, no change to one there is", got)
	}
	if notes := strings.Join(r.table.notes, "|"); !strings.Contains(notes, "below zero") || !strings.Contains(notes, "lost the zeros") {
		t.Errorf("changes to figures are not said: %q", notes)
	}
	if ig := strings.Join(r.table.ignored, ","); ig != "Case Cost,Tax" {
		t.Errorf("ignored %q; a case's cost must never be read as one unit's", ig)
	}
}

func TestReadImportRecognisesAndRepairs(t *testing.T) {
	one := func(head, row string) importReading {
		t.Helper()
		r, ok := reading(t, head+"\n"+row+"\n", ImportMapping{})
		if !ok {
			t.Fatalf("%s: no name", head)
		}
		return r
	}
	for _, c := range []struct{ head, row, field, want string }{
		{"Product_Name *,Sell Price (USD)", `Tea,"$1,250.00"`, "price", "1250.00"},
		{"name;price", "Tea;2,99", "price", "2.99"},
		{"name\tprice", "Tea\tUSD 4.50", "price", "4.50"},
		{"name,price", "Tea,Rs. 250", "price", "250"},
		{"name,price", "Tea,n/a", "price", ""},
		{"name,price", "Tea,abc", "price", "abc"}, // refused later, not free
		{"name,upc", "Tea,0-12000-00129-1", "barcode", "012000001291"},
		{"name,upc", "Tea,00000", "barcode", ""},
		{"name,upc,sku", "Tea,ABC1,abc1", "barcode", ""},
		{"name,item number", "Tea,AB 12", "sku", "AB-12"},
		{"name,on hand", "Tea,12.00", "stock", "12"},
		{"name,on hand", "Tea,1.5", "stock", "1.5"}, // refused later, not rounded
		// Codes that are really 11 digits long keep their length.
		{"name,upc", "Tea,12000001292", "barcode", "12000001292"},
	} {
		if got := one(c.head, c.row).cell(0, c.field); got != c.want {
			t.Errorf("%q / %q: %s = %q, want %q", c.head, c.row, c.field, got, c.want)
		}
	}
	// Windows-1252 text and an inch mark inside a value.
	if got := one("name,price", "Caf\xe9 12\" plate,3").cell(0, "name"); got != `Café 12" plate` {
		t.Errorf("name = %q", got)
	}
	// With no usable heading, the owner chooses.
	r, ok := reading(t, "aaa,bbb\nTea,3\n", ImportMapping{})
	if ok || len(r.columns) != 2 {
		t.Fatalf("unknown headings: ok %v, columns %+v", ok, r.columns)
	}
	r, ok = reading(t, "Tea,3\nCoffee,4\n", ImportMapping{Custom: true, NoHeader: true, Columns: map[string]int{"name": 0, "price": 1, "sku": 99}})
	if !ok || len(r.table.body) != 2 || r.cell(0, "name") != "Tea" || r.cell(1, "price") != "4" {
		t.Fatalf("no header row: ok %v, %+v", ok, r.table)
	}
}

// Every figure is read as meant or refused. None is quietly wrong.
func TestImportFiguresAreRightOrRefused(t *testing.T) {
	const refused = -1
	for _, c := range []struct {
		field, cells string // values one below the other, separated by |
		want         []float64
	}{
		{"price", "1.250,00|2,99", []float64{1250, 2.99}},
		{"price", "2,99|3,49|1.250|1,250|2.5", []float64{2.99, 3.49, refused, refused, 2.5}},
		{"price", "2.99|3.49|2,50|1,250.00|3.499", []float64{2.99, 3.49, 2.5, 1250, refused}},
		{"price", "1,250,00|1,25,000|12,3456", []float64{refused, refused, refused}},
		{"price", "$4|USD 4.50|Rs. 250|€2,50|US$3|.99", []float64{4, 4.5, 250, 2.5, 3, .99}},
		{"price", "cs 24.00|ea 5.00|CR 5.00|5.00-|(5.00)|5%|1e3x|abc", []float64{refused, refused, refused, refused, refused, refused, refused, refused}},
		{"cost", "#REF!|#N/A|#VALUE!", []float64{refused, refused, refused}},
		{"stock", "12,00|1,5|2,50", []float64{12, refused, refused}},
		{"stock", "1,200|1.000|12.0|#REF!|-4", []float64{1200, 1, 12, refused, 0}},
		{"stock", "12,00|1.000", []float64{12, refused}},
		{"stock", "12,00|7,00|1.000", []float64{12, 7, 1000}},
		{"cost", "0,125|0,333|0.5", []float64{.13, .33, .5}},
		{"stock", "0,500|1e3|0x1p4|0x10", []float64{refused, refused, refused, refused}},
		{"price", "1e3|0x10|1E+5", []float64{refused, refused, refused}},
	} {
		src := "name\t" + c.field + "\n"
		for n, v := range strings.Split(c.cells, "|") {
			src += fmt.Sprintf("Product %d\t%s\n", n, v)
		}
		r, ok := reading(t, src, ImportMapping{})
		if !ok {
			t.Fatal("no name")
		}
		plan, err := NewProductService(&fakeProductRepo{}).planTable(context.Background(), 1, r.table)
		if err != nil {
			t.Fatal(err)
		}
		for n, row := range plan.Rows {
			got := map[string]float64{"price": row.product.Price, "cost": row.product.Cost, "stock": float64(row.product.StockQuantity)}[c.field]
			if row.Outcome == ImportError {
				got = refused
			}
			if got != c.want[n] {
				t.Errorf("%s %q in %q: got %v, want %v", c.field, strings.Split(c.cells, "|")[n], c.cells, got, c.want[n])
			}
		}
	}
}

// The decimal mark is the file's, not each column's.
func TestImportDecimalMarkIsTheFiles(t *testing.T) {
	r, _ := reading(t, "Name;Price;Cost;Stock\nTea;2,99;1.850;1.000\nMug;1.250,00;0,99;5\n", ImportMapping{})
	if r.cell(0, "price") != "2.99" || r.cell(0, "cost") != "1850" || r.cell(0, "stock") != "1000" || r.cell(1, "price") != "1250.00" {
		t.Errorf("%q", r.table.body)
	}
}

// A number stored as a number in Excel has a dot for decimals even in a file
// whose prices were typed as text with commas.
func TestImportExcelNumbersAreNotGuessed(t *testing.T) {
	rows := []sheetimport.Row{
		{Line: 1, Cells: []string{"Name", "Price", "Cost", "Stock"}},
		{Line: 2, Cells: []string{"Tea", "2,99", "1.125", "1000"}, Numbers: []bool{false, false, true, true}},
		{Line: 3, Cells: []string{"Mug", "3,50", "1.125", "2"}},
	}
	r, ok := readImport(rows, ImportMapping{})
	if !ok || r.cell(0, "price") != "2.99" || r.cell(0, "cost") != "1.1250" || r.cell(0, "stock") != "1000" || r.cell(1, "cost") != "1125" {
		t.Errorf("%q", r.table.body)
	}
	// The mark survives being stored between the upload and the check.
	b, err := importFile{Sheet: sheetimport.Sheet{Name: "A", Rows: rows}, Others: []string{"B"}}.pack()
	if err != nil {
		t.Fatal(err)
	}
	if back, err := unpackFile(b); err != nil || !back.Sheet.Rows[1].Numbers[2] || back.Sheet.Rows[2].Numbers != nil || back.Others[0] != "B" {
		t.Errorf("%+v %v", back, err)
	}
}

// A Shopify file that was opened and saved again: figures typed as text are
// read like anyone's, and stock is not turned into a number too early.
func TestImportVendorFiguresFollowTheFile(t *testing.T) {
	const head = "Handle\tTitle\tVariant Price\tVariant Inventory Qty\n"
	r, ok := reading(t, head+"tea\tTea\t2,99\t1.000\nmug\tMug\t3,50\t12\n", ImportMapping{})
	if !ok || r.table.source != SourceShopify || r.cell(0, "stock") != "1000" || r.cell(0, "price") != "2.99" {
		t.Errorf("%q %q", r.table.source, r.table.body)
	}
	rows := []sheetimport.Row{
		{Line: 1, Cells: strings.Split(strings.TrimSpace(head), "\t")},
		{Line: 2, Cells: []string{"tea", "Tea", "USD 5.00", "4"}, Numbers: []bool{false, false, false, true}},
	}
	if r, _ = readImport(rows, ImportMapping{}); r.cell(0, "price") != "5.00" || r.cell(0, "stock") != "4" || !slices.Equal(r.table.marks, []string{"USD"}) {
		t.Errorf("%q %q", r.table.body, r.table.notes)
	}
}

// planned reads and plans a file, giving each row as "outcome name price
// stock", or its reason.
func planned(t *testing.T, src string) []string {
	t.Helper()
	r, ok := reading(t, src, ImportMapping{})
	if !ok {
		t.Fatalf("%q: %s", src, r.broken)
	}
	plan, err := NewProductService(&fakeProductRepo{}).planTable(context.Background(), 1, r.table)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, row := range plan.Rows {
		if row.Outcome == ImportCreate {
			out = append(out, fmt.Sprintf("%s %v %d", row.product.Name, row.product.Price, row.product.StockQuantity))
		} else {
			reason, _, _ := strings.Cut(row.Reason, ".")
			out = append(out, row.Outcome+": "+reason)
		}
	}
	return out
}

// A CSV file has to have as many values on every row as it has headings, and
// no quotation mark that joins rows. Otherwise nothing of it is read, and
// the owner is told which lines to look at.
func TestImportRefusesMalformedCSV(t *testing.T) {
	const shop = "Handle,Title,Option1 Name,Option1 Value,Variant SKU,Variant Grams,Variant Price,Status\n"
	many := "name,price\n" + strings.Repeat("Tea,1\n", 20) + strings.Repeat("Tea, green,1\n", 9)
	for src, want := range map[string]string{
		"name,price,stock\nTV,$1,250.00,5\nTea,2,1\n":                                                                      "line 2 doesn't",
		"name,price,stock,notes\nTV,$1,250.00,5\nTea,2.99,7\nMug,3,1\n":                                                    "lines 3, 4 don't",
		"name,price,stock,notes\nTV,1,250.00,5,\nTea,2.99,7,good\nMug,3,1,new\n":                                           "line 2 doesn't",
		"name,brand,cost,price,stock\nMug,,1,3,5\nCup, big,,1,3,\nPan,,1,4,5\n":                                            "line 3 doesn't",
		"name,price,stock\nTea,2\nMug,3,4\nCup,5,6\n":                                                                      "line 2 doesn't",
		"name,price,stock\n\"Big Mug,3,5\nTea,2,1\nPlate 12\",4,9\nEnd,1,1\n":                                              "look joined into one, starting at line 2",
		"name,category,price,stock\nTea,\"Drinks,2,1\nBowl,Dish 12\",5,6\nEnd,x,1,1\n":                                     "starting at line 2",
		"name,category,a,b,price,stock\nTea,\"D,,,2,1\nBowl,12\",,,5,6\nEnd,x,,,1,1\n":                                     "starting at line 2",
		"name,description\n\"Tea,1\nMug 12\",b\n":                                                                          "starting at line 2",
		shop + "tee,Tee,Size,S,101,250,9.99,active\ncup,\"Cup,,,102,250,9.99,active\nmug,Mug 12\",,,103,260,9.99,active\n": "starting at line 3",
		"Handle,Title,Variant Price\ntea,Tea, green,2\n":                                                                   "line 2 doesn't",
		// Headings, or rows, that end with a separator are no way round it.
		"name,price,stock,\nTea,2,7\nTV,$1,250.00,5\nMug,3,1\nPan,4,2\n":       "line 3 doesn't",
		"name,price,stock,\n\"Big Mug,3,5\nPlate 12\",4,9\nTea,1,1\nPan,4,2\n": "starting at line 2",
		"name,price,stock\nTea,2,7,\nTV,1,250.00,5\nMug,3,1,\nPan,4,2\n":       "lines 3, 5 don't",
		"name,price,stock\nTea,2,1\n\"Mug,,3,4\"\nPan,4,2\n":                   "line 3 doesn't",
		// Every row cut in two, under headings with a spare empty one.
		"name,price,stock,\nTea,2,99,5\nMug,3,50,1\n":    "lines 2, 3 don't",
		"name,price,stock,,\nTea,2,99,5,\nMug,3,50,1,\n": "lines 2, 3 don't",
		many: "lines 22, 23, 24, 25, 26 and 4 more don't",
	} {
		r, ok := reading(t, src, ImportMapping{})
		if ok || !strings.Contains(r.broken, want) || !strings.Contains(r.broken, "Nothing was added") || !strings.Contains(r.broken, ".xlsx") {
			t.Errorf("%.80q: ok %v, %q, want %q", src, ok, r.broken, want)
		}
	}
	for src, want := range map[string][]string{
		// Every line, or only the headings, ends with a separator.
		"name,price,stock\nTea,2,1,\nMug,3,4,\n":  {"Tea 2 1", "Mug 3 4"},
		"name,price,stock,\nTea,2,1,\nMug,3,4,\n": {"Tea 2 1", "Mug 3 4"},
		"name,price,stock,\nTea,2,1\nMug,3,4\n":   {"Tea 2 1", "Mug 3 4"},
		// Titles above the headings, and section names and totals between
		// the products, are often printed short.
		"Item list\nPrinted,Dec 20\nname,price,stock\nDRINKS\nTea,2,1\nTotal,1\n": {
			"skip: This row has only a name, like the title of a section", "Tea 2 1", "skip: This looks like a total, not a product"},
		"name,price,stock,aisle\nA,1,100,new\nTea,2,5,\n":                                  {"A 1 100", "Tea 2 5"},
		"name,price,stock\nGum,$1,100\nTea,$2,250\n":                                       {"Gum 1 100", "Tea 2 250"},
		"name,price,description,stock\nTea,2,\"Soft, warm\nand green, too\",4\nMug,1,,2\n": {"Tea 2 4", "Mug 1 2"},
	} {
		if got := planned(t, src); !slices.Equal(got, want) {
			t.Errorf("%q:\ngot  %q\nwant %q", src, got, want)
		}
	}
	if r, ok := reading(t, shop+"tee,Tee,Size,S,101,250,9.99,active\ntee,,,M,102,250,9.99,\ntee,,,L,103,260,9.99,\n", ImportMapping{}); !ok || len(r.table.body) != 3 {
		t.Errorf("an undamaged Shopify file: %v %q", ok, r.broken)
	}
	// In a workbook the cells can't move, and a name on two lines is a name.
	if _, ok := readImport([]sheetimport.Row{{Line: 1, Cells: []string{"Name", "Price", "Stock"}}, {Line: 2, Cells: []string{"Tea\ngreen, large", "2"}}}, ImportMapping{}); !ok {
		t.Error("a workbook with a short row is refused")
	}
	// A complete row that may still hold half an amount is pointed out.
	r, _ := reading(t, "name,price,stock,notes\nTV,1,250.00,5\nTea,2.99,7,good\nMug,3.50,1,new\nPan,4.25,120,x\n", ImportMapping{})
	if notes := strings.Join(r.table.notes, "|"); !strings.Contains(notes, "Check line 2: a whole amount") {
		t.Errorf("notes: %q", notes)
	}
	for src, want := range map[string]bool{
		"name,price,stock,notes\nTV,1,250.00,5\nTea,20,7,a\nMug,35,1,b\n":                                     true,
		"Handle,Title,Variant Price,Variant Inventory Qty,Status\ntv,TV,$1,250.00,5\ntea,Tea,2.99,7,active\n": true,
		"name,price,stock,notes\nTV,USD 1,250.00,5\nTea,USD 2.99,7,a\nMug,USD 3.50,1,b\n":                     true,
		"name,price,stock,notes\nTV,€1,250.00 €,5\nTea,€2.99,7,a\nMug,€3.50,1,b\n":                            true,
		"name,price,stock\nTea,20,100\nMug,35,250\n":                                                          false,
		"name,cost,price\nTea,90,120.00\nMug,35,250.00\nPan,7,9.50\n":                                         false,
	} {
		r, ok := reading(t, src, ImportMapping{})
		if got := strings.Contains(strings.Join(r.table.notes, "|"), "a whole amount next to"); !ok || got != want {
			t.Errorf("%q: pointed out %v, want %v (%q)", src, got, want, r.broken)
		}
	}
	// A title with two cells above headings nobody knows.
	if r, _ := reading(t, "Report,2026\nArtikel,Preis,Bestand\nTee,2,1\nTasse,3,4\n", ImportMapping{}); r.broken != "" || r.columns[0].Name != "Artikel" {
		t.Errorf("%q %+v", r.broken, r.columns)
	}
	if got := planned(t, "Name,UPC,Price\nTotal,111222333,2\nTea,2,1\n"); got[0] != "Total 2 0" {
		t.Errorf("a product called Total with a barcode: %q", got)
	}
}

func TestImportLeavesOutTotalsAndSections(t *testing.T) {
	got := planned(t, "Item list\nName,UPC,Price,On Hand\nDRINKS\nCola,111,2,4\nTotal cereal,222,5,3\nColgate Total,333,4,2\nSubtotal,,7,7\nGrand Total:,,7,7\nTotal for Drinks,,7,7\nDrinks Total,,7,7\nTotal: 30,,7,7\nGrand Total (USD),,7,7\nTotally Nuts,,3,1\nSnacks Total,,4,2\n")
	const total, section = "skip: This looks like a total, not a product", "skip: This row has only a name, like the title of a section"
	if want := []string{section, "Cola 2 4", "Total cereal 5 3", "Colgate Total 4 2", total, total, total, total, total, total, "Totally Nuts 3 1", total}; !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestImportChoosesTheSheetWithProducts(t *testing.T) {
	row := func(cells ...string) sheetimport.Row { return sheetimport.Row{Line: 1, Cells: cells} }
	sheet, others := chooseSheet([]sheetimport.Sheet{
		{Name: "Cover", Rows: []sheetimport.Row{row("Corner Store"), row("Printed", "Dec 20")}},
		{Name: "Too big"},
		{Name: "Drinks", Rows: []sheetimport.Row{row("Name", "Price"), row("Cola", "2")}},
		{Name: "Snacks", Rows: []sheetimport.Row{row("Name", "Price"), row("Chips", "3")}},
	})
	if sheet.Name != "Drinks" || strings.Join(others, ",") != "Cover,Too big,Snacks" {
		t.Errorf("%s, not %q", sheet.Name, others)
	}
	// One word that could be a heading doesn't make a product the headings.
	if r, _ := reading(t, "Artikel,Status,Preis\nTee,Available,2\n", ImportMapping{}); r.columns[0].Name != "Artikel" {
		t.Errorf("headings: %+v", r.columns)
	}
	if got := otherCurrencies([]string{"$", "EUR", "US$"}, "USD"); !slices.Equal(got, []string{"EUR"}) {
		t.Errorf("other currencies: %q", got)
	}
}

func TestImportHeadings(t *testing.T) {
	for head, want := range map[string]map[string]int{
		"Name,Cost (Case),Unit Cost":                      {"cost": 2},
		"Name,Cost [case of 24],Price (Case),Qty (cases)": {},
		"Name,Cost (24pcs),Cost (sleeve),Cost (roll),Cost (bag of 10),Cost (per 12),Cost (12 units),Cost (6 ea),Cost (pkg),Cost (12x),Cost (12pk),Cost (dozen),Cost (24 ct),Cost (per_case),Cost (12pack)": {},
		"Name,Price (Wholesale),Price (Retail)":                             {"price": 2},
		"Name,Cost (1 pc),Price (1 ct)":                                     {"cost": 1, "price": 2},
		"Name,Price (2026),Qty (Store 12)":                                  {"price": 1, "stock": 2},
		"Name,Pack Price,Box Qty":                                           {},
		"Type,SKU,Name,In stock?,Stock,Sale price,Regular price,Categories": {"sku": 1, "stock": 4, "price": 6, "category": 7},
	} {
		n := strings.Count(head, ",") + 1
		r, ok := reading(t, head+"\n"+strings.TrimSuffix(strings.Repeat("9,", n), ",")+"\n", ImportMapping{})
		if !ok {
			t.Fatalf("%s: no name", head)
		}
		for _, f := range []string{"price", "cost", "stock", "category", "sku"} {
			got, has := r.mapping.Columns[f]
			w, wants := want[f]
			if has != wants || got != w {
				t.Errorf("%s: %s is column %d (%v), want %d (%v)", head, f, got, has, w, wants)
			}
		}
	}
	if r, _ := reading(t, "Name,UPC (12 digits)\nTea,012000001291\n", ImportMapping{}); r.cell(0, "barcode") == "" {
		t.Error("UPC (12 digits) is not read as the barcode")
	}
	// A size in a vendor's file is not a figure.
	if r, _ := readImport([]sheetimport.Row{
		{Line: 1, Cells: []string{"Handle", "Title", "Option1 Name", "Option1 Value", "Variant SKU", "Variant Price"}},
		{Line: 2, Cells: []string{"boot", "Boot", "Size", "7.5", "12.5", "80"}, Numbers: []bool{false, false, false, true, true, true}},
	}, ImportMapping{}); r.cell(0, "variant") != "7.5" || r.cell(0, "sku") != "12.5" {
		t.Errorf("%q", r.table.body)
	}
	// An empty column doesn't take the place of one with values.
	if r, _ := reading(t, "Name,Price,Retail\nTea,,3\n", ImportMapping{}); r.cell(0, "price") != "3" {
		t.Errorf("price = %q", r.cell(0, "price"))
	}
	// Several barcodes in one cell.
	if r, _ := reading(t, "Name,UPC\nTea,012000001291 012000001307\n", ImportMapping{}); r.cell(0, "barcodes") != "012000001291\n012000001307" {
		t.Errorf("barcodes = %q", r.cell(0, "barcodes"))
	}
	// One 11-digit code whose check digit happens to work is left alone.
	if r, _ := reading(t, "Name,UPC\nTea,12000001291\n", ImportMapping{}); r.cell(0, "barcode") != "12000001291" {
		t.Errorf("barcode = %q", r.cell(0, "barcode"))
	}
}

func TestImportRefusesUnreadableFiles(t *testing.T) {
	var many strings.Builder
	many.WriteString("name\n")
	for n := range MaxUploadRows + 60 {
		fmt.Fprintf(&many, "p%d\n", n)
	}
	for name, c := range map[string]struct{ src, want string }{
		"empty":       {" \n", "empty"},
		"old Excel":   {"\xD0\xCF\x11\xE0rest", "older Excel"},
		"PDF":         {"%PDF-1.7", "PDF"},
		"broken xlsx": {"PK\x03\x04broken", "could not be opened"},
		"too many":    {many.String(), "10,000"},
	} {
		if _, err := sheetimport.Read([]byte(c.src)); !errors.Is(err, sheetimport.ErrUnreadable) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// importTestDB is an empty, migrated schema with two businesses.
func importTestDB(t *testing.T) (ctx context.Context, pool *pgxpool.Pool, ws, other int) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx = context.Background()
	schema := fmt.Sprintf("import_%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	if pool, err = pgxpool.NewWithConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		pool.Close()
	})
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		name string
		id   *int
	}{{"Corner Store", &ws}, {"Other Store", &other}} {
		if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ($1) RETURNING id`, x.name).Scan(x.id); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, pool, ws, other
}

func startImport(t *testing.T, ctx context.Context, s *ProductImports, ws int, src string) domain.ProductImport {
	t.Helper()
	id, err := s.Upload(ctx, ws, domain.User{Email: "o@example.com"}, "list.csv", strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, getImport(t, ctx, s, ws, id), 1, ""); err != nil {
		t.Fatal(err)
	}
	return getImport(t, ctx, s, ws, id)
}

func getImport(t *testing.T, ctx context.Context, s *ProductImports, ws int, id int64) domain.ProductImport {
	t.Helper()
	i, err := s.Get(ctx, ws, id)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func work(t *testing.T, ctx context.Context, s *ProductImports) {
	t.Helper()
	if worked, err := s.Work(ctx); err != nil || !worked {
		t.Fatalf("work: %v %v", worked, err)
	}
}

func TestProductImportLifecycle(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	inCatalog := func(ws int) int { return count(`SELECT count(*) FROM products WHERE workspace_id = $1`, ws) }

	const csv = "Item,UPC,Retail,Qty\nTea,111,2.50,5\nMug,222,4,3\nIce,,1,2\nBad,333,abc,1\nTea again,111,2,1\n"
	i := startImport(t, ctx, s, ws, csv)
	if err := s.Start(ctx, i, 1, ""); !errors.Is(err, repository.ErrImportChanged) {
		t.Fatalf("second tap on Add: %v", err)
	}
	if inCatalog(ws) != 0 {
		t.Fatal("products were added before the worker ran")
	}
	work(t, ctx, s)
	i = getImport(t, ctx, s, ws, i.ID)
	if i.Status != domain.ImportDone || i.Total != 5 || i.Created != 3 || i.Skipped != 1 || i.Failed != 1 || i.File != nil {
		t.Fatalf("result: %+v", i)
	}
	if n := count(`SELECT count(*) FROM products WHERE workspace_id = $1 AND online_published`, ws); n != 0 {
		t.Errorf("%d products went on the online store", n)
	}
	if n := count(`SELECT count(*) FROM stock_movements WHERE workspace_id = $1 AND reason = 'opening'`, ws); n != 3 {
		t.Errorf("%d opening movements, want 3", n)
	}
	if n := count(`SELECT count(*) FROM accounting_journals WHERE workspace_id = $1`, ws); n != 0 {
		t.Errorf("the import posted %d journal entries", n)
	}
	problems, err := s.Problems(ctx, ws, i.ID, 10)
	if err != nil || len(problems) != 2 || problems[0].Line != 5 || problems[0].Reason == "" {
		t.Fatalf("problems: %+v %v", problems, err)
	}

	// The same file again adds nothing, the product with no code included.
	again := startImport(t, ctx, s, ws, csv)
	work(t, ctx, s)
	if again = getImport(t, ctx, s, ws, again.ID); again.Created != 0 || again.Skipped != 4 || inCatalog(ws) != 3 {
		t.Fatalf("second upload: %+v, %d products", again, inCatalog(ws))
	}

	// Another business sees and changes nothing, and can use the same codes.
	if _, err := s.Get(ctx, other, i.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("another business reads the import: %v", err)
	}
	for name, err := range map[string]error{
		"undo": s.Undo(ctx, other, i.ID), "start": s.Start(ctx, domain.ProductImport{ID: i.ID, WorkspaceID: other, Status: domain.ImportFailed}, 1, ""), "columns": s.SetColumns(ctx, other, i.ID, ImportMapping{}),
	} {
		if !errors.Is(err, repository.ErrImportChanged) {
			t.Errorf("another business can %s: %v", name, err)
		}
	}
	if rows, _ := s.Problems(ctx, other, i.ID, 10); len(rows) != 0 {
		t.Error("another business reads the rows")
	}
	theirs := startImport(t, ctx, s, other, csv)
	work(t, ctx, s)
	if theirs = getImport(t, ctx, s, other, theirs.ID); theirs.Created != 3 || inCatalog(ws) != 3 {
		t.Fatalf("other business: %+v", theirs)
	}

	// Undo leaves what has been edited since.
	list, _ := products.ListProducts(ctx, ws)
	if _, err := products.AdjustStock(ctx, ws, list[0].ID, StockChange{Reason: domain.StockReceived, Quantity: 1}, domain.User{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, ws, i.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, i.ID); i.Status != domain.ImportUndone || i.Removed != 2 || inCatalog(ws) != 1 || inCatalog(other) != 3 {
		t.Fatalf("undo: %+v, %d and %d products left", i, inCatalog(ws), inCatalog(other))
	}
	// After an undo the file can be imported again.
	i = startImport(t, ctx, s, ws, csv)
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, i.ID); i.Created != 2 || inCatalog(ws) != 3 {
		t.Fatalf("import after undo: %+v", i)
	}
}

// What is added is what was shown: a page opened before the columns were
// changed can't approve the new reading.
func TestProductImportApprovesWhatWasShown(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	s := NewProductImports(repository.NewProductImportRepository(repos), NewProductService(repository.NewProductRepository(repos)))
	id, err := s.Upload(ctx, ws, domain.User{}, "a.csv", strings.NewReader("name,price\nTea,1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetColumns(ctx, ws, id, ImportMapping{Custom: true, Columns: map[string]int{"name": 0}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, getImport(t, ctx, s, ws, id), 1, ""); !errors.Is(err, repository.ErrImportChanged) {
		t.Fatalf("an old page approved it: %v", err)
	}
	if err := s.Start(ctx, getImport(t, ctx, s, ws, id), 2, ""); err != nil {
		t.Fatal(err)
	}
	// One at a time in a business.
	second, _ := s.Upload(ctx, ws, domain.User{}, "b.csv", strings.NewReader("name\nMug\n"))
	if err := s.Start(ctx, getImport(t, ctx, s, ws, second), 1, ""); !errors.Is(err, repository.ErrImportBusy) {
		t.Fatalf("two at once: %v", err)
	}
}

// A machine that stops partway: another continues, and nothing is added
// twice, even the products saved after the last recorded progress.
func TestProductImportContinuesAfterACrash(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	repo := repository.NewProductImportRepository(repos)
	s := NewProductImports(repo, NewProductService(repository.NewProductRepository(repos)))
	var b strings.Builder
	b.WriteString("name,opening stock\n")
	for n := range 250 {
		fmt.Fprintf(&b, "Product %d,2\n", n)
	}
	i := startImport(t, ctx, s, ws, b.String())

	dead, err := repo.Claim(ctx, "dead machine")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.Review(ctx, dead)
	if err != nil {
		t.Fatal(err)
	}
	for n := range 30 { // saved, but not recorded
		if _, err := s.addRow(ctx, dead, n, plan.Rows[n], nil); err != nil {
			t.Fatal(err)
		}
	}
	if worked, _ := s.Work(ctx); worked {
		t.Fatal("a second machine took an import that is being worked on")
	}
	if _, err := pool.Exec(ctx, `UPDATE product_imports SET lease_until = NOW() - interval '1 second' WHERE id = $1`, i.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	i = getImport(t, ctx, s, ws, i.ID)
	var n, units int
	if err := pool.QueryRow(ctx, `SELECT count(*), sum(stock_quantity) FROM products WHERE workspace_id = $1`, ws).Scan(&n, &units); err != nil {
		t.Fatal(err)
	}
	if n != 250 || units != 500 || i.Created != 250 || i.Status != domain.ImportDone {
		t.Fatalf("%d products, %d units, %+v", n, units, i)
	}
	if err := repo.SaveRows(ctx, dead, nil); !errors.Is(err, repository.ErrImportLeaseLost) {
		t.Fatalf("the first machine can still write: %v", err)
	}
}

// An owner uploads a new price list for products they already have (#1414).
func TestProductImportUpdatesExistingProducts(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	const csv = "SKU,UPC,Name,Price,Cost,On hand\nTEA-1,111,Tea,2.50,1.10,5\nMUG-1,222,Mug,4.00,2.00,3\nPAN-1,333,Pan,20.00,9.00,2\nCUP-1,444,Cup,3.00,1.00,8\n"
	for _, w := range []int{ws, other} {
		startImport(t, ctx, s, w, csv)
		work(t, ctx, s)
	}
	is := func(when string, w int, want map[string]string) {
		t.Helper()
		list, err := products.ListProducts(ctx, w)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range list {
			if got := fmt.Sprintf("%.2f %.2f %d", p.Price, p.Cost, p.StockQuantity); want[p.SKU] != "" && got != want[p.SKU] {
				t.Errorf("%s: %s is %s, want %s", when, p.SKU, got, want[p.SKU])
			}
		}
	}
	find := func(sku string) domain.Product {
		t.Helper()
		list, _ := products.ListProducts(ctx, ws)
		for _, p := range list {
			if p.SKU == sku {
				return p
			}
		}
		t.Fatalf("no %s", sku)
		return domain.Product{}
	}

	// Matched by code whatever the name says. Blank and 0 change nothing, two
	// products' codes on one row are refused, and a new code is a new product.
	const list = "SKU,UPC,Name,Price,Cost,On hand\nTEA-1,,Green tea,2.75,1.20,9\n,222,,5.00,,7\nPAN-1,,Pan,0,9.00,2\nCUP-1,111,Cup,9,9,9\nCUP-1,,Cup,3.00,1.00,8\nNEW-1,,Tea,6.00,,1\nTEA-1,,Tea,99,,\n"
	id, err := s.Upload(ctx, ws, by, "prices.csv", strings.NewReader(list))
	if err != nil {
		t.Fatal(err)
	}
	review := func() ImportReview {
		t.Helper()
		r, err := s.Review(ctx, getImport(t, ctx, s, ws, id))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := review(); r.Update != 0 || r.Matched != 5 || r.Create != 1 || r.Digest() != "" {
		t.Fatalf("updates are on without being chosen: %+v", r.ImportPreview)
	}
	set := func(fields ...string) {
		t.Helper()
		m := map[string]bool{"name": true} // never a choice
		for _, f := range fields {
			m[f] = true
		}
		if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), m); err != nil {
			t.Fatal(err)
		}
	}
	set("price")
	if r := review(); r.Update != 2 || r.Rows[0].Change.Cost != nil || r.Rows[0].Change.Stock != nil {
		t.Fatalf("price only: %+v", r.ImportPreview)
	}
	set("price", "cost", "stock")
	r := review()
	var got []string
	for _, row := range r.Rows {
		got = append(got, row.Outcome)
	}
	if want := []string{ImportUpdate, ImportUpdate, ImportSkip, ImportError, ImportSkip, ImportCreate, ImportSkip}; !slices.Equal(got, want) || r.Rows[1].Name != "Mug" {
		t.Fatalf("outcomes %v, want %v", got, want)
	}
	if !strings.Contains(strings.Join(r.Notes, "|"), "1 price or cost is 0 in your file") {
		t.Errorf("a price of 0 is not mentioned: %q", r.Notes)
	}

	// What was shown is what is done: a price edited in the meantime, or no
	// sign of having seen the changes, stops it.
	i := getImport(t, ctx, s, ws, id)
	if err := s.Start(ctx, i, i.Revision, ""); !errors.Is(err, ErrImportStale) {
		t.Fatalf("started without the changes having been shown: %v", err)
	}
	mug := find("MUG-1")
	edit := func(p domain.Product, price float64) {
		t.Helper()
		if _, err := products.UpdateProduct(ctx, ws, p.ID, ProductEdit{Name: p.Name, SKU: p.SKU, Unit: p.Unit, Status: p.Status, Barcodes: p.Barcodes, Price: price, Cost: p.Cost}, p.UpdatedAt, by, true); err != nil {
			t.Fatal(err)
		}
	}
	edit(mug, 4.5)
	if err := s.Start(ctx, i, i.Revision, r.Digest()); !errors.Is(err, ErrImportStale) {
		t.Fatalf("started on figures nobody saw: %v", err)
	}
	r = review()
	if err := s.Start(ctx, i, i.Revision, r.Digest()); err != nil {
		t.Fatal(err)
	}
	// Edited between the approval and the work: left alone, and said so.
	edit(find("MUG-1"), 4.75)
	work(t, ctx, s)
	i = getImport(t, ctx, s, ws, id)
	if i.Status != domain.ImportDone || i.Updated != 1 || i.Created != 1 || i.Skipped != 4 || i.Failed != 1 || i.Processed() != 7 || i.Basis != nil {
		t.Fatalf("result: %+v", i)
	}
	is("after the import", ws, map[string]string{"TEA-1": "2.75 1.20 9", "MUG-1": "4.75 2.00 3", "PAN-1": "20.00 9.00 2", "CUP-1": "3.00 1.00 8", "NEW-1": "6.00 0.00 1"})
	is("the other business", other, map[string]string{"TEA-1": "2.50 1.10 5", "MUG-1": "4.00 2.00 3"})
	if p := find("TEA-1"); p.Name != "Tea" || !slices.Equal(p.Barcodes, []string{"111"}) {
		t.Errorf("more than the figures changed: %+v", p)
	}
	var reason, note string
	if err := pool.QueryRow(ctx, `SELECT reason, note FROM stock_movements WHERE product_id = $1 ORDER BY id DESC LIMIT 1`, find("TEA-1").ID).Scan(&reason, &note); err != nil || reason != domain.StockCounted || note != "Import of prices.csv" {
		t.Errorf("stock movement: %s, %q, %v", reason, note, err)
	}
	var journals int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM accounting_journals`).Scan(&journals); err != nil || journals != 0 {
		t.Errorf("%d journal entries, %v", journals, err)
	}

	// The same file again has nothing left to do for the tea.
	first := id
	if id, err = s.Upload(ctx, ws, by, "prices.csv", strings.NewReader(list)); err != nil {
		t.Fatal(err)
	}
	set("price", "cost", "stock")
	if r := review(); r.Update != 1 || r.Rows[0].Reason != "Already up to date." || r.Create != 0 {
		t.Fatalf("the same file again: %+v", r.ImportPreview)
	}

	// Undo gives back the old figures and takes the new product out.
	if err := s.Undo(ctx, ws, first); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, first); i.Status != domain.ImportUndone || i.Restored != 1 || i.Removed != 1 {
		t.Fatalf("undo: %+v", i)
	}
	is("after the undo", ws, map[string]string{"TEA-1": "2.50 1.10 5", "MUG-1": "4.75 2.00 3"})
}

// A machine stops between changes; a sale comes before an undo.
func TestProductImportUpdateOnceAndUndoSafely(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	repo := repository.NewProductImportRepository(repos)
	s := NewProductImports(repo, products)
	var before, after strings.Builder
	before.WriteString("SKU,Name,Price,On hand\n")
	after.WriteString("SKU,Price,On hand\n") // a price list has no names
	for n := range 30 {
		fmt.Fprintf(&before, "S-%d,Product %d,1.00,10\n", n, n)
		fmt.Fprintf(&after, "S-%d,2.00,20\n", n)
	}
	startImport(t, ctx, s, ws, before.String())
	work(t, ctx, s)
	id, err := s.Upload(ctx, ws, domain.User{}, "new.csv", strings.NewReader(after.String()))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), map[string]bool{"price": true, "stock": true}); err != nil {
		t.Fatal(err)
	}
	i := getImport(t, ctx, s, ws, id)
	r, err := s.Review(ctx, i)
	if err != nil || r.Update != 30 || r.Create != 0 || r.Errors != 0 {
		t.Fatalf("a price list without names: %+v %v", r.ImportPreview, err)
	}
	if err := s.Start(ctx, i, i.Revision, r.Digest()); err != nil {
		t.Fatal(err)
	}
	dead, err := repo.Claim(ctx, "dead")
	if err != nil {
		t.Fatal(err)
	}
	for n := range 7 {
		if err := repo.ApplyChange(ctx, dead, importedRow(n, r.Rows[n]), *r.Rows[n].Change); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.ApplyChange(ctx, dead, importedRow(3, r.Rows[3]), *r.Rows[3].Change); err == nil {
		t.Fatal("one row was applied twice")
	}
	if _, err := pool.Exec(ctx, `UPDATE product_imports SET lease_until = NOW() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if err := repo.ApplyChange(ctx, dead, importedRow(8, r.Rows[8]), *r.Rows[8].Change); err == nil {
		t.Fatal("the dead machine can still write")
	}
	var units, moves int
	if err := pool.QueryRow(ctx, `SELECT sum(stock_quantity), (SELECT count(*) FROM stock_movements WHERE workspace_id = $1 AND reason = 'counted') FROM products WHERE workspace_id = $1 AND price = 2`, ws).Scan(&units, &moves); err != nil {
		t.Fatal(err)
	}
	if i = getImport(t, ctx, s, ws, id); units != 600 || moves != 30 || i.Updated != 30 || i.Processed() != 30 {
		t.Fatalf("%d units, %d counts, %+v", units, moves, i)
	}
	// One is sold since: it keeps its new figures, the others go back.
	list, _ := products.ListProducts(ctx, ws)
	if _, err := products.AdjustStock(ctx, ws, list[0].ID, StockChange{Reason: domain.StockDamaged, Quantity: 1}, domain.User{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, ws, id); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if err := pool.QueryRow(ctx, `SELECT sum(stock_quantity) FROM products WHERE workspace_id = $1 AND price = 1`, ws).Scan(&units); err != nil {
		t.Fatal(err)
	}
	if i = getImport(t, ctx, s, ws, id); units != 290 || i.Restored != 29 || i.Removed != 0 || i.Status != domain.ImportUndone {
		t.Fatalf("undo: %d units, %+v", units, i)
	}
}

// Rows that could put a figure on the wrong product, or hide which one it is.
func TestProductImportUpdateMatching(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	startImport(t, ctx, s, ws, "SKU,Name,Price,On hand,Family,Variant\nA,Tea,2,5,,\nB,Mug,4,5,,\n1001,Cola 20 oz,2.29,40,,\nH-1,Shirt,10,5,Shirt,Red\n")
	work(t, ctx, s)
	list, _ := products.ListProducts(ctx, ws)
	id := map[string]int{}
	for _, p := range list {
		id[p.SKU] = p.ID
	}
	if _, err := products.SavePack(ctx, ws, id["B"], PackInput{Name: "Case", Units: 12, Price: 40, SKU: "B-CASE", Barcodes: []string{"99999999"}, Active: true}, by, true); err != nil {
		t.Fatal(err)
	}
	draft := func(src string, fields ...string) (domain.ProductImport, ImportReview) {
		t.Helper()
		n, err := s.Upload(ctx, ws, by, "list.csv", strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, f := range fields {
			m[f] = true
		}
		if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, n), m); err != nil {
			t.Fatal(err)
		}
		i := getImport(t, ctx, s, ws, n)
		r, err := s.Review(ctx, i)
		if err != nil {
			t.Fatal(err)
		}
		return i, r
	}
	// A case's code is never the product, on its own or beside another's.
	for _, src := range []string{"SKU,UPC,Price\nA,99999999,40\nA,,3\n", "SKU,UPC,Price\nB,99999999,41\nA,,3\n", "SKU,UPC,Price\n,99999999,42\nA,,3\n", "SKU,Name,Price\nB-CASE,Mugs,43\nA,Tea,3\n"} {
		if _, r := draft(src, "price"); r.Rows[0].Outcome != ImportError || !strings.Contains(r.Rows[0].Reason, "code of Case of Mug") || r.Update != 1 {
			t.Errorf("%q: %+v", src, r.Rows)
		}
	}
	if _, r := draft("SKU,Name,Price\nB-CASE,Mugs,43\n"); r.Create != 0 {
		t.Errorf("a case is added as a new product: %+v", r.Rows)
	}
	// The catalog's name is shown, and the file's when it differs.
	_, r := draft("SKU,Name,Price\n1001,Motor oil 5W-30,39.99\nA,TEA,3\nB,Mug large,5\n", "price")
	if x := r.Rows[0]; x.Name != "Cola 20 oz" || x.Theirs != "Motor oil 5W-30" || !x.Unlike {
		t.Errorf("%+v", x)
	}
	if x := r.Rows[1]; x.Name != "Tea" || x.Theirs != "" || x.Unlike {
		t.Errorf("%+v", x)
	}
	if x := r.Rows[2]; x.Name != "Mug" || x.Theirs != "Mug large" || x.Unlike {
		t.Errorf("%+v", x)
	}
	if _, r := draft("SKU,Name,Price\n1001,Motor oil 20 oz,39.99\n", "price"); !r.Rows[0].Unlike {
		t.Error("a shared size makes two products alike")
	}
	// Units received after the page was opened aren't counted away unseen.
	i, r := draft("SKU,On hand\nA,9\n", "stock")
	if _, err := products.AdjustStock(ctx, ws, id["A"], StockChange{Reason: domain.StockDamaged, Quantity: 1}, by); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, i, i.Revision, r.Digest()); !errors.Is(err, ErrImportStale) {
		t.Errorf("a count over stock nobody saw: %v", err)
	}
	// Stock below zero says nothing about a product that is there.
	if _, r := draft("SKU,On hand\nA,-3\nB,6\n", "stock"); r.Update != 1 || r.Rows[0].Reason != "Already up to date." {
		t.Errorf("%+v", r.Rows)
	}
	// Headings we don't know: ask for the name, unless the codes are known.
	if _, r := draft("SKU,Artikel,Price\nX-1,Tee,2\nX-2,Tasse,3\n"); !r.NeedsName {
		t.Errorf("not asked for the name: %+v", r.Rows)
	}
	if _, r := draft("SKU,Price\nA,3\nX-2,3\n", "price"); r.NeedsName || r.Update != 1 || r.Rows[1].Reason != "No product in your catalog has this code." {
		t.Errorf("%+v", r.Rows)
	}
	// Names are no code: two brands can have the same title and variant.
	if _, r := draft("Handle,Title,Option1 Name,Option1 Value,Variant SKU,Variant Price\nshirt,Shirt,Color,Red,,12.50\nshirt,,,Blue,,13.50\n", "price"); r.Update != 0 || r.Rows[0].Outcome != ImportSkip || r.Create != 1 {
		t.Errorf("%+v", r.Rows)
	}
}

// A made-to-order product has no stock: no file gives it any, not even when
// it became one after the owner approved the count.
func TestProductImportLeavesDishStockAlone(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	repo := repository.NewProductRepository(repos)
	products := NewProductService(repo)
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	made := map[string]int{}
	for _, p := range []domain.Product{{SKU: "WINGS", Name: "Wings", Price: 9, Cost: 3, MadeToOrder: true}, {SKU: "SOUP", Name: "Soup", Price: 5, Cost: 2}, {SKU: "TEA", Name: "Tea", Price: 2, Cost: 1}} {
		p.WorkspaceID = ws
		p, err := products.CreateProduct(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		made[p.SKU] = p.ID
	}
	n, err := s.Upload(ctx, ws, by, "count.csv", strings.NewReader("SKU,Price,On hand\nWINGS,9.00,12\nSOUP,5.00,7\nTEA,2.00,8\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, n), map[string]bool{"price": true, "stock": true}); err != nil {
		t.Fatal(err)
	}
	i := getImport(t, ctx, s, ws, n)
	r, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	if r.Update != 2 || r.Rows[0].Outcome != ImportSkip || r.Rows[0].Reason != "Made to order, so its stock isn't counted." {
		t.Fatalf("%+v", r.Rows)
	}
	if err := s.Start(ctx, i, i.Revision, r.Digest()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = false WHERE id = $1`, made["SOUP"]); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	for sku, want := range map[string]int{"WINGS": 0, "SOUP": 0, "TEA": 8} {
		if p, err := products.GetProduct(ctx, ws, made[sku]); err != nil || p.StockQuantity != want {
			t.Errorf("%s: %d in stock, want %d (%v)", sku, p.StockQuantity, want, err)
		}
	}

	// The products page of a large catalog counts as the plain one does.
	list, err := products.ListProducts(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	var want repository.ProductTotals
	for _, p := range list {
		want.Total++
		want.Active++
		if p.OnReorderList() {
			want.Restock++
		}
		if !p.MadeToOrder && p.ReorderLevel <= 0 {
			want.NoReorderLevel++
		}
		if !p.MadeToOrder && p.StockQuantity <= 0 {
			want.OutOfStock++
		}
		if !p.MadeToOrder {
			want.CostValue += p.Cost * float64(p.StockQuantity)
			want.RetailValue += p.Price * float64(p.StockQuantity)
		}
	}
	if got, err := repo.Totals(ctx, ws); err != nil || got != want || got.CostValue != 8 {
		t.Errorf("totals %+v, want %+v (%v)", got, want, err)
	}
}

// The database refuses to save partway, every time. What was added is on
// record, and an undo finds all of it, recorded or not.
func TestProductImportStopsAndUndoesInFull(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	s := NewProductImports(repository.NewProductImportRepository(repos), NewProductService(repository.NewProductRepository(repos)))
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF NEW.name = 'Product 30' THEN RAISE EXCEPTION 'disk full' USING ERRCODE = '53100'; END IF; RETURN NEW; END $$;
		CREATE TRIGGER full_disk BEFORE INSERT ON products FOR EACH ROW EXECUTE FUNCTION full_disk()`); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("name\n")
	for n := range 50 {
		fmt.Fprintf(&b, "Product %d\n", n)
	}
	i := startImport(t, ctx, s, ws, b.String())
	for range 10 {
		s.Work(ctx)
		if _, err := pool.Exec(ctx, `UPDATE product_imports SET lease_until = NOW() - interval '1 second' WHERE lease_until IS NOT NULL`); err != nil {
			t.Fatal(err)
		}
	}
	if i = getImport(t, ctx, s, ws, i.ID); i.Status != domain.ImportFailed || i.Created != 30 {
		t.Fatalf("after repeated failures: %+v", i)
	}
	// As if the last rows had never been recorded.
	if _, err := pool.Exec(ctx, `DELETE FROM product_import_rows WHERE position > 10`); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, ws, i.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1`, ws).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if i = getImport(t, ctx, s, ws, i.ID); left != 0 || i.Status != domain.ImportUndone || i.Removed != 30 || i.Created != 30 {
		t.Fatalf("%d products left, %+v", left, i)
	}
}

// A file that takes its machine down each time doesn't keep other
// businesses waiting, and is stopped.
func TestProductImportThatCrashesDoesNotBlockOthers(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	repos := repository.New(pool)
	repo := repository.NewProductImportRepository(repos)
	s := NewProductImports(repo, NewProductService(repository.NewProductRepository(repos)))
	bad := startImport(t, ctx, s, ws, "name\nTea\n")
	good := startImport(t, ctx, s, other, "name\nTea\n")
	die := func() int64 {
		t.Helper()
		if _, err := repo.GiveUp(ctx, maxImportAttempts); err != nil {
			t.Fatal(err)
		}
		i, err := repo.Claim(ctx, "dies")
		if errors.Is(err, repository.ErrNotFound) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE product_imports SET lease_until = NOW() - interval '1 second' WHERE id = $1`, i.ID); err != nil {
			t.Fatal(err)
		}
		return i.ID
	}
	if first, second := die(), die(); first != bad.ID || second != good.ID {
		t.Fatalf("turns went to %d and %d", first, second)
	}
	turns := 2
	for ; turns < 50 && die() != 0; turns++ {
	}
	if turns != 2*maxImportAttempts || getImport(t, ctx, s, ws, bad.ID).Status != domain.ImportFailed {
		t.Fatalf("%d turns, %+v", turns, getImport(t, ctx, s, ws, bad.ID))
	}
}

// TestProductImportLargeCatalog adds 10,000 products to a business that has
// 2,000. Set IMPORT_ROWS to change the size.
func TestProductImportLargeCatalog(t *testing.T) {
	if testing.Short() || os.Getenv("PERF") != "1" {
		t.Skip("set PERF=1 to run")
	}
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	s := NewProductImports(repository.NewProductImportRepository(repos), NewProductService(repository.NewProductRepository(repos)))
	var b strings.Builder
	b.WriteString("Item #,UPC,Description,Dept,Retail,Unit Cost,Qty On Hand,Vendor\n")
	for n := range MaxUploadRows {
		fmt.Fprintf(&b, "I%d,%d,Convenience product number %d,Dept %d,2.99,1.20,12,Vendor %d\n", n, 400000000000+n, n, n%40, n%25)
	}
	t0 := time.Now()
	id, err := s.Upload(ctx, ws, domain.User{}, "big.csv", strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	up := time.Since(t0)
	t0 = time.Now()
	r, err := s.Review(ctx, getImport(t, ctx, s, ws, id))
	if err != nil || r.Create != MaxUploadRows {
		t.Fatalf("review: %d %v", r.Create, err)
	}
	check := time.Since(t0)
	if err := s.Start(ctx, getImport(t, ctx, s, ws, id), 1, ""); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	work(t, ctx, s)
	add := time.Since(t0)
	i := getImport(t, ctx, s, ws, id)
	if i.Created != MaxUploadRows {
		t.Fatalf("%+v", i)
	}
	next, err := s.Upload(ctx, ws, domain.User{}, "new.csv", strings.NewReader(strings.ReplaceAll(b.String(), ",2.99,", ",3.09,")))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, next), map[string]bool{"price": true}); err != nil {
		t.Fatal(err)
	}
	u := getImport(t, ctx, s, ws, next)
	if r, err = s.Review(ctx, u); err != nil || r.Update != MaxUploadRows {
		t.Fatalf("review of the update: %d %v", r.Update, err)
	}
	if err := s.Start(ctx, u, u.Revision, r.Digest()); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	work(t, ctx, s)
	t.Logf("%d rows: update %v", MaxUploadRows, time.Since(t0))
	if err := s.Undo(ctx, ws, next); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	work(t, ctx, s)
	t.Logf("%d rows: change back %v", MaxUploadRows, time.Since(t0))
	if u = getImport(t, ctx, s, ws, next); u.Restored != MaxUploadRows {
		t.Fatalf("%+v", u)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET updated_at = created_at`); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, ws, id); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	work(t, ctx, s)
	t.Logf("%d rows: read %v, check %v, add %v, undo %v", MaxUploadRows, up, check, add, time.Since(t0))
	if i = getImport(t, ctx, s, ws, id); i.Removed != MaxUploadRows {
		t.Fatalf("undo: %+v", i)
	}
}
