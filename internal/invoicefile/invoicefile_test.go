package invoicefile

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	currencies "aumkeeper/internal/currency"
	"aumkeeper/internal/sheetimport"
)

var usd = currencies.For("USD")

func read(t *testing.T, csv string) (File, error) {
	t.Helper()
	sheets, err := sheetimport.Read([]byte(csv))
	if err != nil {
		t.Fatalf("%v\n%s", err, csv)
	}
	return Read(sheets, usd, AsFileSays)
}

func mustRead(t *testing.T, csv string) File {
	t.Helper()
	f, err := read(t, csv)
	if err != nil {
		t.Fatalf("%v\n%s", err, csv)
	}
	return f
}

// said is a line in short: "2 of 12 at 2500", or its problem.
func said(l Line) string {
	if l.Problem != "" {
		return l.Problem
	}
	return fmt.Sprintf("%d of %d at %d", l.Units, l.Size, l.Cents)
}

func TestEveryHeadingSpelling(t *testing.T) {
	for _, h := range strings.Split("Barcode|UPC|UPC Code|EAN|GTIN|SKU|SKU #|Item Number|Item No.|Item #|ITEM_CODE|Item code|Product Code|Stock Code", "|") {
		f := mustRead(t, h+",Qty,Cost\nA-100,2,3.00\n")
		if !slices.Equal(f.Lines[0].Codes, []string{"A-100"}) || f.Columns[0] != (Column{"Product code", h}) {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Name|Item|Particulars|Description|Item Description|Product Name|Product", "|") {
		if f := mustRead(t, h+",Qty,Cost\nCola,2,3.00\n"); f.Lines[0].Name != "Cola" || f.Columns[0].Use != "Description" {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Qty|QTY.|Quantity|Shipped|Qty Shipped|Units|Units Shipped|Pieces|Qty Invoiced|Qty (units)|Delivered", "|") {
		if f := mustRead(t, "Name,"+h+",Cost\nCola,2,3.00\n"); said(f.Lines[0]) != "2 of 1 at 300" {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Cases|Cases Shipped|Qty (cases)|Quantity [cs]", "|") {
		if f := mustRead(t, "Name,"+h+",Pack,Cost,Total\nCola,2,12,25.00,50.00\n"); said(f.Lines[0]) != "2 of 12 at 2500" {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Pack|Pack Size|Case Size|Units per Case|Units/Case|Case Qty|Case Pack|Units in a case", "|") {
		if f := mustRead(t, "Name,Cases,"+h+",Case cost\nCola,2,12,25.00\n"); said(f.Lines[0]) != "2 of 12 at 2500" {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Cost|Price|Rate|Net cost|Net Price|Your cost|Cost (USD)|Price USD|Unit cost|Unit Price|Cost (each)|Price each", "|") {
		if f := mustRead(t, "Name,Qty,"+h+"\nCola,2,3.00\n"); said(f.Lines[0]) != "2 of 1 at 300" {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Case cost|Case Price|Cost/Case|Price per case|Cost (per case)", "|") {
		if f := mustRead(t, "Name,Cases,Pack,"+h+"\nCola,2,12,25.00\n"); said(f.Lines[0]) != "2 of 12 at 2500" {
			t.Errorf("%s: %+v", h, f)
		}
	}
	for _, h := range strings.Split("Amount|Extended|Ext.|Ext Price|Extension|Total|Line Total|Extended Cost|Total ($)", "|") {
		if f := mustRead(t, "Name,Qty,Cost,"+h+"\nCola,2,3.00,7.00\n"); !strings.Contains(f.Lines[0].Problem, "2 × $3.00 is $6.00, but its total is $7.00") {
			t.Errorf("%s: %+v", h, f)
		}
	}
	// Any order, tabs, and a column nothing is read from.
	f := mustRead(t, "Total\tCost\tNotes\tShipped\tOrdered\tDescription\tUPC\n6.00\t3.00\tcold\t2\t5\tCola\t0123\n")
	if said(f.Lines[0]) != "2 of 1 at 300" || !slices.Equal(f.NotUsed, []string{"Notes", "Ordered"}) {
		t.Errorf("another order: %+v", f)
	}
	// "Item" is the number when a description stands beside it.
	if f := mustRead(t, "Item,Description,Qty,Cost\nA-1,Cola,2,3.00\n"); f.Lines[0].Name != "Cola" || !slices.Equal(f.Lines[0].Codes, []string{"A-1"}) {
		t.Errorf("Item beside Description: %+v", f)
	}
}

func TestPreambleTotalsAndBlankRows(t *testing.T) {
	f := mustRead(t, `Corner Wholesale,,,,
"12 Market St, Garland",,,,
Supplier:,Corner Wholesale,,,
Invoice #: CW-77,,Date,2026-12-24,
,,,,

UPC,Description,Qty,Cost,Ext
0123,Cola,2,3.00,6.00
,,,,

0124,Tea,"1,200",$1.50,"$1,800.00"
UPC,Description,Qty,Cost,Ext
0125,Gum,2.00,.50,1.00
Freight,,,,12.00
,Subtotal:,,,"1,807.00"
,,Total,,"1,807.00"
Grand Total,,1204,,"1,807.00"
`)
	var got []string
	for _, l := range f.Lines {
		got = append(got, said(l))
	}
	if want := []string{"2 of 1 at 300", "1200 of 1 at 150", "2 of 1 at 50", "it doesn't say how many arrived"}; !slices.Equal(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
	if f.Supplier != "Corner Wholesale" || f.Invoice != "CW-77" || f.Lines[0].Row != 8 {
		t.Errorf("supplier %q, invoice %q, first line %d", f.Supplier, f.Invoice, f.Lines[0].Row)
	}
	// Two answers are none, and a label is no value.
	f = mustRead(t, "Invoice No,A-1,\nInvoice No,A-2,\nVendor:,Invoice Date:,\nUPC,Qty,Cost\n0123,2,3.00\n")
	if f.Supplier != "" || f.Invoice != "" {
		t.Errorf("supplier %q, invoice %q, want neither", f.Supplier, f.Invoice)
	}
}

func TestMoneyAndQuantities(t *testing.T) {
	for in, want := range map[string]string{
		"3": "300", "3.5": "350", "$3.00": "300", " 3.0000 ": "300", "USD 3.00": "300", "3.00 USD": "300", "1,234.50": "123450", "12,34,567.00": "123456700", ".50": "50", "0": "0",
		"2.0833": "isn't in whole cents", "€3.00": "can't be read", "Rs 3.00": "can't be read", "-3.00": "below zero", "(3.00)": "below zero", "3.00-": "below zero",
		"1,23.00": "can't be read", "abc": "can't be read", "=1+1": "can't be read", "1e3": "can't be read", "$$3": "can't be read", "9999999999.99": "too large", "99999999999999999999": "can't be read",
	} {
		cents, problem := amount(in, usd)
		if got := fmt.Sprint(cents); problem != "" && !strings.Contains(problem, want) || problem == "" && got != want {
			t.Errorf("%q: %s %q, want %s", in, got, problem, want)
		}
	}
	npr := currencies.For("NPR")
	for in, want := range map[string]int64{"Rs 1,23,456.50": 12345650, "Rs.500": 50000, "NPR 20": 2000} {
		if cents, problem := amount(in, npr); cents != want || problem != "" {
			t.Errorf("%q: %d %s, want %d", in, cents, problem, want)
		}
	}
	if _, problem := amount("$5.00", npr); problem == "" {
		t.Error("dollars were read as rupees")
	}
	for in, want := range map[string]string{"2": "2", "2.00": "2", "1,200": "1200", "2.5": "isn't a whole number", "-2": "below zero", "2 CS": "can't be read", "99999999": "too large", "": "can't be read"} {
		n, problem := wholeNumber(in, 10_000_000)
		if problem != "" && !strings.Contains(problem, want) || problem == "" && fmt.Sprint(n) != want {
			t.Errorf("quantity %q: %d %q, want %s", in, n, problem, want)
		}
	}
	for _, csv := range []string{"Name;Qty;Cost\nCola;2;2,99\n", "Name;Qty;Cost;Total\nCola;2;3;1.234,50\n"} {
		if _, err := read(t, csv); err == nil || !strings.Contains(err.Error(), "comma before the cents") {
			t.Errorf("%q: %v", csv, err)
		}
	}
}

// Every branch of the case rule (see meaning).
func TestCaseRule(t *testing.T) {
	const unknown, opposite, costUnknown, noSize = "whether 2 means cases or single units", "don't fit what the headings say", "whether the cost is for a case or a single unit", "doesn't say how many units are in one"
	for _, c := range []struct{ head, line, want string }{
		// No case size, or a case of 1.
		{"Qty,Pack,Cost,Total", "2,,3.00,6.00", "2 of 1 at 300"},
		{"Qty,Pack,Cost,Total", "2,1,3.00,6.00", "2 of 1 at 300"},
		{"Qty,Pack,Cost,Total", "2,,3.00,6.01", "2 × $3.00 is $6.00, but its total is $6.01"},
		{"Cases,Pack,Case cost,Total", "2,1,3.00,6.00", "2 of 1 at 300"},
		{"Cases,Pack,Cost,Total", "2,,25.00,50.00", noSize},
		{"Qty,Pack,Case cost,Total", "2,,25.00,50.00", noSize},
		{"Qty,UOM,Cost,Total", "2,CS,25.00,50.00", noSize},
		{"Qty,UOM,Cost,Total", "2,EA,3.00,6.00", "2 of 1 at 300"},
		{"Qty,UOM,Cost,Total", "2,DZ,3.00,6.00", "isn't clear"},
		{"Units,UOM,Cost,Total", "2,CS,3.00,6.00", "isn't clear"},
		// Quantity × cost = total.
		{"Cases,Pack,Cost,Total", "2,12,25.00,50.00", "2 of 12 at 2500"},
		{"Cases,Pack,Unit price,Total", "2,12,25.00,50.00", "2 of 12 at 2500"},
		{"Qty,Pack,Case cost,Total", "2,12,25.00,50.00", "2 of 12 at 2500"},
		{"Qty,UOM,Pack,Unit price,Total", "2,CS,12,25.00,50.00", "2 of 12 at 2500"},
		{"Units,Pack,Unit cost,Total", "24,12,2.00,48.00", "24 of 1 at 200"},
		{"Units,Pack,Cost,Total", "24,12,2.00,48.00", "24 of 1 at 200"},
		{"Units,Pack,Case cost,Total", "2,12,25.00,50.00", opposite},
		{"Qty,Pack,Cost,Total", "2,12,25.00,50.00", unknown},
		{"Qty,Pack,Unit price,Total", "2,12,25.00,50.00", unknown},
		// Quantity × case size × cost = total.
		{"Qty,Pack,Cost,Total", "2,12,2.10,50.40", "2 of 12 at 2520"},
		{"Qty,Pack,Unit cost,Total", "2,12,2.10,50.40", "2 of 12 at 2520"},
		{"Cases,Pack,Cost,Total", "2,12,2.10,50.40", "2 of 12 at 2520"},
		{"Units,Pack,Cost,Total", "2,12,2.10,50.40", opposite},
		{"Qty,Pack,Case cost,Total", "2,12,2.10,50.40", opposite},
		// Neither, by a cent, and a unit cost that isn't whole cents.
		{"Cases,Pack,Case cost,Total", "2,12,25.00,50.01", "2 × $25.00 is $50.00, but its total is $50.01"},
		{"Cases,Pack,Unit cost,Total", "2,12,2.08,50.00", "but its total is $50.00"},
		{"Cases,Pack,Unit cost,Total", "2,12,2.0833,50.00", "its cost isn't in whole cents"},
		{"Cases,Pack,Case cost,Total", "2,12,25.00,0.00", "but its total is $0.00"},
		// No total: the headings alone.
		{"Cases,Pack,Case cost", "2,12,25.00", "2 of 12 at 2500"},
		{"Qty,Pack,Case cost", "2,12,25.00", unknown},
		{"Cases,Pack,Unit cost", "2,12,2.10", eitherCost},
		{"Cases,Pack,Unit cost", "2,12,0.00", "2 of 12 at 0"},
		{"Units,Pack,Unit cost", "24,12,2.10", "24 of 1 at 210"},
		{"Units,Pack,Case cost", "24,12,25.00", opposite},
		{"Cases,Pack,Cost", "2,12,25.00", costUnknown},
		{"Units,Pack,Cost", "24,12,2.10", costUnknown},
		{"Qty,Pack,Unit cost", "2,12,2.10", unknown},
		{"Qty,Pack,Cost", "2,12,25.00", unknown},
		{"Cases,Pack,Case cost,Total", "2,12,25.00,", "2 of 12 at 2500"},
		// For nothing.
		{"Cases,Pack,Cost,Total", "2,12,0.00,0.00", "2 of 12 at 0"},
		{"Units,Pack,Cost,Total", "24,12,0.00,0.00", "24 of 1 at 0"},
		{"Qty,Pack,Cost,Total", "2,12,0.00,0.00", unknown},
		// Figures that can't be used.
		{"Cases,Pack,Case cost,Total", "2,12/20oz,25.00,50.00", "how many are in a case can't be read"},
		{"Cases,Pack,Case cost,Total", "2,0,25.00,50.00", "how many are in a case is 0"},
		{"Cases,Pack,Case cost,Total", "0,12,25.00,0.00", "none arrived"},
		{"Cases,Pack,Case cost,Total", "-2,12,25.00,-50.00", "as on a return or credit"},
		{"Cases,Pack,Case cost,Total", "2,12,,50.00", "it has no cost"},
		{"Cases,Pack,Case cost,Total", "101,100000,1.00,101.00", "too many units"},
		{"Cases,Pack,Case cost,Total", "200000,2,900000000.00,", "too large"},
		{"Cases,Pack,Case size,Case cost", "2,12,24,25.00", "two columns disagree on how many"},
		{"Cases,Pack,Case size,Case cost", "2,12,12,25.00", "2 of 12 at 2500"},
		{"Qty,Cost,Amount,Total", "2,3.00,6.00,6.50", "two columns disagree on the line's total"},
		{"Qty,Cost,Total", "2,#FORMULA!,6.00", "a formula without a saved result"},
	} {
		f := mustRead(t, "Name,"+c.head+"\nCola,"+c.line+"\n")
		if got := said(f.Lines[0]); !strings.Contains(got, c.want) || c.want[0] >= '0' && c.want[0] <= '9' && f.Lines[0].Problem == "" && got != c.want {
			t.Errorf("%s: %s: %s, want %s", c.head, c.line, got, c.want)
		}
	}
	// A file whose every line is ambiguous gives no line at all.
	f := mustRead(t, "Name,Qty,Pack,Cost,Total\nCola,2,12,25.00,50.00\nTea,1,24,30.00,30.00\nGum,3,6,4.00,12.00\n")
	for _, l := range f.Lines {
		if !strings.Contains(l.Problem, "cases or single units") {
			t.Errorf("%s: %s", l.Name, said(l))
		}
	}
	if len(f.Lines) != 3 {
		t.Errorf("%d lines, want 3", len(f.Lines))
	}
}

// What the owner says counts only where the file doesn't decide.
func TestOwnersWordForTheQuantity(t *testing.T) {
	const unknown, saidCases, saidUnits = "whether 2 means cases or single units", "you said the quantity counts cases, but", "you said the quantity counts single units, but the file says cases"
	for _, c := range []struct{ head, line, file, cases, units string }{
		// The file is silent.
		{"Qty,Pack,Cost,Total", "2,12,25.00,50.00", unknown, "2 of 12 at 2500", "2 of 1 at 2500"},
		{"Shipped,Pack,Unit price,Ext", "2,12,25.00,50.00", unknown, "2 of 12 at 2500", "2 of 1 at 2500"},
		{"Qty,Pack,Cost", "2,12,25.00", unknown, "2 of 12 at 2500", "2 of 1 at 2500"},
		{"Qty,Pack,Unit price", "2,12,25.00", unknown, "for a case or for a single unit", "2 of 1 at 2500"},
		{"Qty,Pack,Unit price,Total", "2,12,0.00,0.00", unknown, "2 of 12 at 0", "2 of 1 at 0"},
		{"Cases,Pack,Cost", "2,12,25.00", "whether the cost is", "2 of 12 at 2500", saidUnits},
		{"Units,Pack,Cost", "24,12,2.00", "whether the cost is", saidCases + " the file says single units", "24 of 1 at 200"},
		{"Qty,UOM,Pack,Cost", "24,EA,12,2.00", "whether the cost is", saidCases + " the file says single units", "24 of 1 at 200"},
		{"Qty,UOM,Pack,Cost", "2,CS,12,25.00", "whether the cost is", "2 of 12 at 2500", saidUnits},
		// A cost's heading doesn't say what the quantity counts.
		{"Qty,Pack,Case cost", "2,12,25.00", unknown, "2 of 12 at 2500", "you said the quantity counts single units, but its cost is for a case"},
		{"Qty,Pack,Case cost", "2,12,0.00", unknown, "2 of 12 at 0", "you said the quantity counts single units, but its cost is for a case"},
		{"Qty,Pack,Case cost,Total", "2,12,0.00,0.00", unknown, "2 of 12 at 0", "you said the quantity counts single units, but its cost is for a case"},
		// Never a cost the file doesn't state or confirm.
		{"Cases,Pack,Unit price", "2,12,25.00", eitherCost, eitherCost, eitherCost},
		{"Qty,UOM,Pack,Unit price", "2,CS,12,25.00", eitherCost, eitherCost, eitherCost},
		{"Cases,Pack,Unit price,Total", "2,12,2.10,50.40", "2 of 12 at 2520", "2 of 12 at 2520", "2 of 12 at 2520"},
		// The file decides.
		{"Qty,Pack,Cost,Total", "2,12,2.10,50.40", "2 of 12 at 2520", "2 of 12 at 2520", "2 of 12 at 2520"},
		{"Qty,UOM,Pack,Cost,Total", "24,EA,12,2.00,48.00", "24 of 1 at 200", "24 of 1 at 200", "24 of 1 at 200"},
		{"Qty,UOM,Pack,Cost,Total", "2,CS,12,25.00,50.00", "2 of 12 at 2500", "2 of 12 at 2500", "2 of 12 at 2500"},
		{"Qty,Pack,Case cost,Total", "2,12,25.00,50.00", "2 of 12 at 2500", "2 of 12 at 2500", "2 of 12 at 2500"},
		{"Qty,Pack,Cost,Total", "2,1,3.00,6.00", "2 of 1 at 300", "2 of 1 at 300", "2 of 1 at 300"},
		{"Qty,UOM,Cost,Total", "2,EA,3.00,6.00", "2 of 1 at 300", "2 of 1 at 300", "2 of 1 at 300"},
		// No choice makes up for what is missing or wrong.
		{"Qty,Pack,Cost,Total", "2,,25.00,50.00", "2 of 1 at 2500", saidCases + " the file doesn't say how many", "2 of 1 at 2500"},
		{"Qty,UOM,Cost,Total", "2,CS,25.00,50.00", "how many units are in one", "how many units are in one", "how many units are in one"},
		{"Qty,Pack,Cost,Total", "2,12,25.00,51.00", "but its total is $51.00", "but its total is $51.00", "but its total is $51.00"},
		{"Units,Pack,Case cost,Total", "2,12,25.00,50.00", "don't fit", "don't fit", "don't fit"},
		{"Qty,UOM,Pack,Cost,Total", "2,DZ,12,25.00,50.00", "isn't clear", "isn't clear", "isn't clear"},
		{"Qty,Pack,Cost,Total", "2,12,2.0833,50.00", "whole cents", "whole cents", "whole cents"},
	} {
		sheets, err := sheetimport.Read([]byte("Name," + c.head + "\nCola," + c.line + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		for counts, want := range map[Counts]string{AsFileSays: c.file, Cases: c.cases, Units: c.units} {
			f, err := Read(sheets, usd, counts)
			if err != nil {
				t.Fatal(err)
			}
			l := f.Lines[0]
			if got := said(l); !strings.Contains(got, want) || l.Problem == "" && got != want {
				t.Errorf("%s: %s, choice %d: %s, want %s", c.head, c.line, counts, got, want)
			}
			if undecided := counts == AsFileSays && (want == unknown || want == "whether the cost is"); l.Undecided != undecided {
				t.Errorf("%s: %s, choice %d: undecided %v", c.head, c.line, counts, l.Undecided)
			}
		}
	}
}

func TestRefusals(t *testing.T) {
	for csv, want := range map[string]string{
		"Name,Cost\nCola,3.00\n":                                 "which column says how many arrived",
		"Name,Ordered,Cost\nCola,2,3.00\n":                       "not how many arrived",
		"Name,Qty\nCola,2\n":                                     "which column says the cost",
		"Name,Qty,Units,Cost\nCola,2,24,3.00\n":                  "“Qty” and “Units”",
		"Name,Qty,Qty,Cost\nCola,2,2,3.00\n":                     "“Qty” and “Qty”",
		"Name,Qty,Case cost,Unit cost\nCola,2,24,2\n":            "“Case cost” and “Unit cost”",
		"Name,Qty,Price,Net price\nCola,2,3.00,2.50\n":           "“Price” and “Net price”",
		"Name,Qty,List,Net\nCola,12,2.50,27.00\n":                "which column says the cost",
		"Name,Cases shipped,Units shipped,Cost\nCola,2,24,3\n":   "“Cases shipped” and “Units shipped”",
		"Qty,Cost\n2,3.00\n":                                     "row with the column names",
		"Dear customer\nthank you\n":                             "row with the column names",
		"Cola,2,3.00\nTea,4,5.00\n":                              "row with the column names",
		"Name,Qty,Cost\n":                                        "no lines",
		"Name,Qty,Cost\nTotal,,\n":                               "no lines",
		"Name,Qty,Cost\n\"Cola,2,3.00\nTea,\",2,3.00\nGum,1,1\n": "quotation mark that joins it",
	} {
		if f, err := read(t, csv); err == nil || !strings.Contains(err.Error(), want) || f.Lines != nil {
			t.Errorf("%q: %v %+v, want %q", csv, err, f, want)
		}
	}
	// Shipped wins over the others, and a column with nothing in it is none.
	if f := mustRead(t, "Name,Ordered,Qty,Shipped,Cost\nCola,5,5,2,3.00\n"); said(f.Lines[0]) != "2 of 1 at 300" {
		t.Errorf("shipped: %+v", f)
	}
	if f := mustRead(t, "Name,Qty,Units,Cost\nCola,2,,3.00\n"); said(f.Lines[0]) != "2 of 1 at 300" {
		t.Errorf("an empty column: %+v", f)
	}
}

func TestAtMost200Lines(t *testing.T) {
	csv := "Name,Qty,Cost\n" + strings.Repeat("Cola,1,1.00\n", 200)
	if f := mustRead(t, csv+"Total,200,\n"); len(f.Lines) != 200 {
		t.Errorf("%d lines, want 200", len(f.Lines))
	}
	if f, err := read(t, csv+"Tea,1,1.00\n"); err == nil || !strings.Contains(err.Error(), "201 lines") || f.Lines != nil {
		t.Errorf("201 lines: %v, %d taken", err, len(f.Lines))
	}
}

func TestDamagedRowsAndSheets(t *testing.T) {
	f := mustRead(t, "Name,Qty,Cost\nCola, diet,2,3.00\nTea,2\n,4,3.00\n,4,\n")
	if len(f.Lines) != 3 || !strings.Contains(f.Lines[0].Problem, "wrong headings") || !strings.Contains(f.Lines[1].Problem, "wrong headings") || !strings.Contains(f.Lines[2].Problem, "no product code") {
		t.Errorf("%+v", f.Lines)
	}
	row := func(line int, cells ...string) sheetimport.Row { return sheetimport.Row{Line: line, Cells: cells} }
	hidden := row(3, "Tea", "2", "3")
	hidden.Hidden = true
	f, err := Read([]sheetimport.Sheet{
		{Name: "Summary", Rows: []sheetimport.Row{row(1, "Description", "Total"), row(2, "Drinks", "6")}},
		{Name: "Lines", Rows: []sheetimport.Row{row(1, "Name", "Qty", "Cost"), row(2, "Cola", "2", "3"), hidden}},
		{Name: "More", Rows: []sheetimport.Row{row(1, "Name", "Qty", "Cost"), row(2, "Gum", "2", "3")}},
	}, usd, AsFileSays)
	if err != nil || f.Sheet != "Lines" || !slices.Equal(f.OtherSheets, []string{"Summary", "More"}) || len(f.Lines) != 2 || said(f.Lines[0]) != "2 of 1 at 300" || !strings.Contains(f.Lines[1].Problem, "hidden") {
		t.Errorf("%+v %v", f, err)
	}
}

// all reads a file under each choice, which must not matter to it, and gives
// its lines in short.
func all(t *testing.T, csv string, cur currencies.Currency) []string {
	t.Helper()
	sheets, err := sheetimport.Read([]byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	var first []string
	for _, counts := range []Counts{AsFileSays, Cases, Units} {
		f, err := Read(sheets, cur, counts)
		if err != nil {
			t.Fatalf("%v\n%s", err, csv)
		}
		var got []string
		for _, l := range f.Lines {
			if l.Undecided {
				t.Errorf("undecided, choice %d: %s", counts, said(l))
			}
			got = append(got, said(l))
		}
		if first == nil {
			first = got
		} else if !slices.Equal(got, first) {
			t.Errorf("choice %d reads %q, not %q\n%s", counts, got, first, csv)
		}
	}
	return first
}

func TestUnknownUnitOfMeasure(t *testing.T) {
	for _, uom := range []string{"CT", "CS/12", "CS12", "6PK", "BG", "N/A"} {
		for _, csv := range []string{"UPC,Qty,UOM,Price,Ext\n0555555555551,2," + uom + ",25.00,50.00\n", "UPC,Qty,UOM,Pack,Price,Ext\n0555555555551,2," + uom + ",12,25.00,50.00\n"} {
			if got := all(t, csv, usd); got[0] != "the file counts it in “"+uom+"”, a unit we don't know" {
				t.Errorf("%s: %q", uom, got)
			}
		}
	}
	for _, uom := range []string{"CA", "C/S", "ca."} {
		if got := all(t, "UPC,Qty,UOM,Price,Ext\n0555555555551,2,"+uom+",25.00,50.00\n", usd); !strings.Contains(got[0], "how many units are in one") {
			t.Errorf("%s without a case size: %q", uom, got)
		}
		if got := all(t, "UPC,Qty,UOM,Pack,Price,Ext\n0555555555551,2,"+uom+",12,25.00,50.00\n", usd); got[0] != "2 of 12 at 2500" {
			t.Errorf("%s of 12: %q", uom, got)
		}
	}
}

func TestBackOrders(t *testing.T) {
	for _, h := range []string{"Back Ordered", "Backorder", "B/O", "Qty B/O", "BO", "Qty BO", "B O"} {
		got := all(t, "UPC,Qty,"+h+",UOM,Price\n1,5,2,EA,2.00\n2,5,0,EA,2.00\n3,5,,EA,2.00\n4,5,0.00,EA,2.00\n5,5,-,EA,2.00\n", usd)
		if want := "the file shows “2” under “" + h + "”, and doesn't say whether “Qty” is what was ordered or what arrived"; got[0] != want || !slices.Equal(got[1:], slices.Repeat([]string{"5 of 1 at 200"}, 4)) {
			t.Errorf("%s: %q", h, got)
		}
	}
	for _, h := range []string{"Shipped", "Qty Delivered", "Received"} {
		if got := all(t, "UPC,"+h+",Back Ordered,UOM,Price\n1,5,2,EA,2.00\n", usd); got[0] != "5 of 1 at 200" {
			t.Errorf("%s: %q", h, got)
		}
	}
}

func TestRowsAfterTheTotal(t *testing.T) {
	for _, total := range []string{",TOTAL,,,4.00", ",,Total,,4.00", ",,,Total:,4.00"} {
		f := mustRead(t, "UPC,Description,Qty,Cost,Ext\n049000000001,a,2,2.00,4.00\n"+total+"\nBACK ORDERED - NOT SHIPPED,,,,\n049000000002,b,5,2.00,10.00\n,Grand total,,,14.00\n")
		if len(f.Lines) != 3 || said(f.Lines[0]) != "2 of 1 at 200" || said(f.Lines[1]) != "it comes after the total on line 3 of the file" || said(f.Lines[2]) != said(f.Lines[1]) || !f.Lines[2].Aside || f.Lines[2].Quantity != "5" {
			t.Errorf("%s: %+v", total, f.Lines)
		}
	}
}

func TestNetAndRate(t *testing.T) {
	one := func(csv string) string { return said(mustRead(t, csv).Lines[0]) }
	if got := one("Name,Qty,Rate,Net\nCola,12,2.50,27.00\n"); got != "12 × $2.50 is $30.00, but its total is $27.00" {
		t.Errorf("Net as the total: %s", got)
	}
	if got := one("Name,Qty,Rate,Net Amount\nCola,12,2.50,30.00\n"); got != "12 of 1 at 250" {
		t.Errorf("Net Amount as the total: %s", got)
	}
	// Beside another total it has to agree, however it is written.
	for line, want := range map[string]string{"30.00,27.00": totalsDisagree, "30.00,30": "12 of 1 at 250", "30.00,": "12 of 1 at 250", ",30.00": "12 of 1 at 250", ",27.00": "but its total is $27.00", "30.00,n/a": "its net total can't be read"} {
		f := mustRead(t, "Name,Qty,Price,Amount,Net\nCola,12,2.50,"+line+"\n")
		if got := said(f.Lines[0]); !strings.Contains(got, want) || !slices.Contains(f.Columns, Column{"Net total", "Net"}) {
			t.Errorf("Amount and Net of %s: %s, want %s", line, got, want)
		}
	}
	// As invoices are headed in Nepal and India.
	sheets, err := sheetimport.Read([]byte("S.N.,Particulars,Qty,Rate,Amount\n1,Wai Wai,20,Rs 25.00,Rs. 500\n2,Oil,2,\"1,250.50\",\"2,501.00\"\n3,Ghee,2,200/-,400\n,Total,,,3401\n"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := Read(sheets, currencies.For("NPR"), AsFileSays)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range f.Lines {
		got = append(got, said(l))
	}
	if want := []string{"20 of 1 at 2500", "2 of 1 at 125050", "its cost can't be read as an amount in NPR"}; !slices.Equal(got, want) {
		t.Errorf("a rupee invoice: %q, want %q", got, want)
	}
}

// A discounted line goes in only when a net total shows that its cost is what
// was paid.
func TestDiscountsAndDeposits(t *testing.T) {
	const before = "and its cost may be from before that. Enter it by hand at what was paid"
	for _, h := range []string{"Discount", "Disc %", "Deposit", "Allowance", "Promo", "Rebate", "Trade Discount", "Scheme", "Cash Disc", "Less"} {
		got := all(t, "UPC,Units,"+h+",Price,Total\n1,12,10%,2.50,\n2,12,1.00,2.50,30.00\n3,12,1.00,2.50,27.00\n4,12,0.00,2.50,\n5,12,$0.00,2.50,\n6,12,,2.50,30.00\n", usd)
		out := func(v string) string {
			return "the file shows a discount or deposit on it (“" + v + "” under “" + h + "”), " + before
		}
		if want := []string{out("10%"), out("1.00"), out("1.00"), "12 of 1 at 250", "12 of 1 at 250", "12 of 1 at 250"}; !slices.Equal(got, want) {
			t.Errorf("%s: %q", h, got)
		}
	}
	for _, c := range []struct{ head, line, want string }{
		{"Units,Rate,Amount,Discount,Net Amount", "12,2.50,30.00,3.00,27.00", before},
		{"Units,Rate,Amount,Discount,Net Amount", "12,2.50,30.00,0.00,30.00", "12 of 1 at 250"},
		{"Units,Rate,Amount,Discount,Net Amount", "12,2.50,30.00,3.00,", before},
		{"Units,Rate,Amount,Discount,Net Amount", "12,2.25,27.00,3.00,27.00", "12 of 1 at 225"},
		{"Units,Rate,Discount,Net", "12,2.25,3.00,27.00", "12 of 1 at 225"},
		{"Units,Rate,Discount,Net", "12,2.50,3.00,27.00", before},
		{"Units,Rate,Discount", "12,2.50,3.00", before},
		// Net of the discount, but another total says otherwise.
		{"Units,Rate,Amount,Discount,Net", "12,2.25,30.00,3.00,27.00", totalsDisagree},
		{"Cases,Pack,Case cost,Discount,Net", "2,12,24.00,2.00,48.00", "2 of 12 at 2400"},
		{"Cases,Pack,Unit cost,Discount,Net", "2,12,2.00,2.00,48.00", before},
	} {
		if got := all(t, "Name,"+c.head+"\nCola,"+c.line+"\n", usd); !strings.HasSuffix(got[0], c.want) {
			t.Errorf("%s: %s: %q, want %q", c.head, c.line, got[0], c.want)
		}
	}
	f := mustRead(t, "Name,Units,Rate,Discount\nCola,12,2.50,0\n")
	if !slices.Equal(f.Discounts, []string{"Discount"}) || slices.ContainsFunc(f.Columns, func(c Column) bool { return c.Heading == "Discount" }) || len(f.NotUsed) != 0 {
		t.Errorf("the discount column: %+v", f)
	}
}

// Which of the two the owner's word settled.
func TestWhatTheOwnersWordSettled(t *testing.T) {
	for _, c := range []struct {
		head, line     string
		counts         Counts
		quantity, cost bool
	}{
		{"Qty,Pack,Cost,Total", "2,12,25.00,50.00", Cases, true, false},
		{"Qty,Pack,Cost,Total", "2,12,25.00,50.00", Units, true, false},
		{"Qty,Pack,Cost", "2,12,25.00", Cases, true, true},
		{"Qty,Pack,Case cost", "2,12,25.00", Cases, true, false},
		{"Qty,Pack,Unit cost", "2,12,25.00", Units, true, false},
		{"Cases,Pack,Cost", "2,12,2.10", Cases, false, true},
		{"Units,Pack,Cost", "24,12,2.10", Units, false, true},
		{"Units,Pack,Cost", "24,12,2.10", Cases, false, false}, // left out
		{"Cases,Pack,Case cost", "2,12,25.00", Cases, false, false},
		{"Qty,Pack,Cost,Total", "2,12,2.10,50.40", Cases, false, false},
		{"Qty,Pack,Cost", "2,12,25.00", AsFileSays, false, false},
	} {
		sheets, err := sheetimport.Read([]byte("Name," + c.head + "\nCola," + c.line + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		f, err := Read(sheets, usd, c.counts)
		if err != nil {
			t.Fatal(err)
		}
		if l := f.Lines[0]; l.QuantityByOwner != c.quantity || l.CostByOwner != c.cost {
			t.Errorf("%s: %s, choice %d: quantity %v, cost %v", c.head, c.line, c.counts, l.QuantityByOwner, l.CostByOwner)
		}
	}
}

func TestOnlyNegativeFiguresAreBelowZero(t *testing.T) {
	for in, below := range map[string]bool{
		"-3.00": true, "3.00-": true, "(3.00)": true, "-$3.00": true, "$-3.00": true, "($3.00)": true, "$(3.00)": true, "−3": true, "(1,234.50)": true,
		"2026-03-04": false, "200/-": false, "3.00 (case)": false, "5-6": false, "-": false, "(case)": false, "-0.00": false, "3.00": false, "--3": false,
	} {
		_, problem := amount(in, usd)
		if got := strings.Contains(problem, "below zero"); got != below || !below && in != "3.00" && !strings.Contains(problem, "can't be read") {
			t.Errorf("%q: %q", in, problem)
		}
	}
	if _, problem := wholeNumber("2026-03-04", 100); problem != "can't be read" {
		t.Errorf("a date as a quantity: %q", problem)
	}
}
