package shopifyorders

import (
	"encoding/csv"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func rowsOf(t *testing.T, s string) []Row {
	t.Helper()
	r := csv.NewReader(strings.NewReader(s))
	r.FieldsPerRecord = -1
	all, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var out []Row
	for i, c := range all {
		out = append(out, Row{Line: i + 1, Cells: c})
	}
	return out
}

func read(t *testing.T, s string) File {
	t.Helper()
	f, err := Read(rowsOf(t, s), time.UTC, "US")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The shape of the first real migration: 15 drafts, 249 product lines, and
// #D10 with 54 lines, 269 items and a total of 1,118.29. The file is made up.
func TestReadDraftExport(t *testing.T) {
	src, err := os.ReadFile("testdata/draft_orders_synthetic.csv")
	if err != nil {
		t.Fatal(err)
	}
	f := read(t, string(src))
	lines := 0
	for _, o := range f.Orders {
		lines += len(o.Lines)
		if len(o.Problems) > 0 {
			t.Errorf("%s: %v", o.Number, o.Problems)
		}
		if a := o.Settle(); !a.Adds || a.Sum() != a.Total || a.Total != *o.Total {
			t.Errorf("%s does not add up: %+v", o.Number, a)
		}
	}
	if len(f.Orders) != 15 || lines != 249 || len(f.Ignored) != 0 {
		t.Fatalf("%d orders, %d lines, ignored %v", len(f.Orders), lines, f.Ignored)
	}
	d := f.Orders[0]
	if d.Number != "#D10" || d.Name != "Aimam" || d.Company != "Exotic king smoke shop" || d.Status != StatusInvoiceSent ||
		d.Date.Format(time.DateOnly) != "2026-10-29" || len(d.Lines) != 54 || d.Units() != 269 || *d.Total != 111829 {
		t.Errorf("#D10: %s %s %s %s %s %d lines %d units %d", d.Number, d.Name, d.Company, d.Status, d.Date, len(d.Lines), d.Units(), *d.Total)
	}
	// What the check page sends back reads as the same orders.
	again := read(t, Write(f.Orders))
	for i := range f.Orders {
		a, b := f.Orders[i], again.Orders[i]
		a.Line, b.Line = 0, 0
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s changed on the way:\n%+v\n%+v", a.Number, a, b)
		}
	}
}

func TestReadProblems(t *testing.T) {
	const head = "Name,Created at,Total,Billing Name,Lineitem quantity,Lineitem name,Lineitem price\n"
	for _, c := range []struct{ row, want string }{
		{"#D1,,5.00,Sam,1,Tea,5.00", "no date"},
		{"#D1,3/4/20x6,5.00,Sam,1,Tea,5.00", "can't be read"},
		{"#D1,2026-10-29,5.00,Sam,1.5,Tea,5.00", "quantity"},
		{"#D1,2026-10-29,5.00,Sam,0,Tea,5.00", "quantity"},
		{"#D1,2026-10-29,5.00,Sam,1,Tea,5.005", "price"},
		{"#D1,2026-10-29,5.00,Sam,1,Tea,-5", "price"},
		{"#D1,2026-10-29,abc,Sam,1,Tea,5.00", "total"},
		{"#D1,2026-10-29,5.00,Sam,1,,5.00", "no name or SKU"},
		{"#D1,2026-10-29,5.00,Sam,,,", "no product lines"},
		{"#,2026-10-29,5.00,Sam,1,Tea,5.00", "order number"},
		{"#D1,2026-10-29,5.00,Sam,1,Tea,5.00\n#D1,2026-10-29,9.00,Sam,1,Tea,5.00", "two different values"},
	} {
		o := read(t, head+c.row).Orders[0]
		if !strings.Contains(strings.Join(o.Problems, " "), c.want) {
			t.Errorf("%q: problems %v, want %q", c.row, o.Problems, c.want)
		}
	}
	if _, err := Read(rowsOf(t, "Customer,Product,Quantity\nSam,Tea,1"), nil, ""); err != ErrNotOrders {
		t.Errorf("a list of new orders: %v", err)
	}
	if _, err := Read(rowsOf(t, head+",2026-10-29,5,Sam,1,Tea,5"), nil, ""); err == nil || !strings.Contains(err.Error(), "no order number") {
		t.Errorf("a line without a number: %v", err)
	}
	if f := read(t, "Secret,"+head+"x,#D1,2026-10-29,5.00,Sam,1,Tea,5.00"); len(f.Ignored) != 1 || f.Ignored[0] != "Secret" {
		t.Errorf("ignored: %v", f.Ignored)
	}
}

// An export app's layout: other names, one number for several rows, and rows
// for the discount and shipping.
func TestReadAppExport(t *testing.T) {
	f := read(t, `ID,Name,Status,Created At,Invoice Sent At,Customer: First Name,Customer: Last Name,Customer: Email,Price: Total,Price: Subtotal,Line: Type,Line: Name,Line: SKU,Line: Quantity,Line: Price
1,#D7,open,2026-11-02T03:30:00Z,,Ann,Lee,ANN@example.com,12.00,10.00,Line Item,Tea,T1,2,5.00
,,,,,,,,,,Shipping Line,Standard,,1,2.00
2,#D8,completed,2026-11-02,,Ann,Lee,ann@example.com,5.00,5.00,Line Item,Tea,T1,1,5.00`)
	if len(f.Orders) != 2 {
		t.Fatalf("%d orders", len(f.Orders))
	}
	a := f.Orders[0]
	if a.Name != "Ann Lee" || a.Email != "ann@example.com" || len(a.Lines) != 1 || a.Status != StatusOpen || f.Orders[1].Status != StatusCompleted {
		t.Errorf("%+v", a)
	}
	// 12.00 with no shipping column can't be explained from the file, so it is
	// kept and said, never adjusted.
	if m := a.Settle(); m.Adds || m.Total != 1200 {
		t.Errorf("%+v", m)
	}
}

// The first owner's own file: a draft copied into the New orders list, with the
// prices in the notes. The names and amounts here are made up.
func TestReadPricesInNotes(t *testing.T) {
	const head = "Customer,Product,Quantity,Date,Order number,Notes\n"
	o := read(t, head+`Moon Shop,DK1,4,2026-10-29,#D9,Shopify draft #D9; original unit price USD 4.55; original line total USD 18.20; original order total USD 1023.20
Moon Shop,"P9,dk2",10,2026-10-29,#D9,"Shopify draft #D9; original unit price USD 100.50; original line total USD 1,005.00; original order total USD 1023.20"`).Orders[0]
	if len(o.Problems) > 0 || o.Name != "Moon Shop" || o.Notes != "Shopify draft #D9" || o.Currency != "USD" || len(o.Lines) != 2 ||
		o.Lines[0].Unit != 455 || o.Lines[1].Unit != 10050 || o.Lines[1].Name != "P9,dk2" || *o.Total != 102320 || !o.Settle().Adds {
		t.Errorf("%+v", o)
	}
	o = read(t, head+"Moon Shop,DK1,4,2026-10-29,#D9,original unit price USD 4.55; original line total USD 18.00").Orders[0]
	if !strings.Contains(strings.Join(o.Problems, " "), "line total") {
		t.Errorf("a line that doesn't come to its total: %v", o.Problems)
	}
	if _, err := Read(rowsOf(t, head+"Moon Shop,DK1,4,2026-10-29,#D9,call first"), nil, ""); err != ErrNotOrders {
		t.Errorf("a list without prices: %v", err)
	}
}

func TestSettle(t *testing.T) {
	p := func(c int64) *int64 { return &c }
	two := []Line{{Quantity: 2, Unit: 500, Discount: 100}, {Quantity: 1, Unit: 300}} // 9.00 and 3.00
	for name, c := range map[string]struct {
		o    Order
		want Amounts
	}{
		"plain":                       {Order{Lines: two, Total: p(1200)}, Amounts{Lines: 1200, Total: 1200, Adds: true}},
		"tax added":                   {Order{Lines: two, Tax: p(99), Total: p(1299)}, Amounts{Lines: 1200, Tax: 99, Total: 1299, Adds: true}},
		"tax inside":                  {Order{Lines: two, Tax: p(99), Total: p(1200)}, Amounts{Lines: 1200, Tax: 99, Inclusive: true, Total: 1200, Adds: true}},
		"discount on its own":         {Order{Lines: two, Discount: p(200), Total: p(1000)}, Amounts{Lines: 1200, Discount: 200, Total: 1000, Adds: true}},
		"discount includes the lines": {Order{Lines: two, Discount: p(300), Total: p(1000)}, Amounts{Lines: 1200, Discount: 200, Total: 1000, Adds: true}},
		"discount only in subtotal":   {Order{Lines: two, Subtotal: p(1000), Shipping: p(50), Total: p(1050)}, Amounts{Lines: 1200, Discount: 200, Shipping: 50, Total: 1050, Adds: true}},
		"no total":                    {Order{Lines: two, Subtotal: p(1000)}, Amounts{Lines: 1200, Discount: 200, Total: 1000, Adds: true}},
		"unexplained":                 {Order{Lines: two, Total: p(1111)}, Amounts{Lines: 1200, Total: 1111}},
	} {
		if got := c.o.Settle(); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestDate(t *testing.T) {
	texas := time.FixedZone("CST", -6*3600)
	for _, c := range []struct{ in, country, want string }{
		{"2026-10-29 23:59:59 -0500", "US", "2026-10-29"}, // the store's own day
		{"2026-10-30T03:00:00Z", "US", "2026-10-29"},
		{"2026-10-30T02:00:00+00:00", "US", "2026-10-29"},
		{"2026-10-30 02:00:00 +0000", "US", "2026-10-29"},
		{"10/29/2026 14:05", "US", "2026-10-29"},
		{"29/10/2026", "NP", "2026-10-29"},
		{"3/4/2026", "NP", ""},
		{"3/4/2026", "US", "2026-03-04"},
		{"13/13/2026", "US", ""},
		{"Oct 29, 2026", "US", "2026-10-29"},
		{"1026-10-29", "US", ""},
	} {
		d, why := Date(c.in, texas, c.country)
		if got := d.Format(time.DateOnly); c.want == "" && why == "" || c.want != "" && got != c.want {
			t.Errorf("%q in %s: %s %q, want %q", c.in, c.country, got, why, c.want)
		}
	}
}

func TestMoney(t *testing.T) {
	for in, want := range map[string]int64{"1,118.29": 111829, "$4": 400, "0.5": 50, "4.50000": 450, ".99": 99, "12.": 1200} {
		if got, ok := Money(in); !ok || got != want {
			t.Errorf("%q = %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "-1", "1,2", "3,00", "1.005", "NaN", "1e5", "12345678901"} {
		if got, ok := Money(in); ok {
			t.Errorf("%q was read as %d", in, got)
		}
	}
}

func TestMatchCustomer(t *testing.T) {
	c := NewCustomers([]Customer{
		{ID: 1, Name: "Exotic King Smoke Shop", Company: "Exotic King Smoke Shop, LLC"},
		{ID: 2, Name: "Sam Porter", Company: "Corner Mart", Email: "Sam@example.com", Phone: "555-010-0001"},
		{ID: 3, Name: "Sam Porter", Company: "Other Mart"},
		{ID: 4, Name: "Rita Moss", Phone: "555-010-0009"},
	})
	for name, x := range map[string]struct {
		o    Order
		id   int
		like []int
	}{
		"business, other spelling": {Order{Name: "Aimam", Company: "Exotic king smoke shop"}, 1, nil},
		"business as the name":     {Order{Name: "EXOTIC KING SMOKE SHOP"}, 1, nil},
		"email":                    {Order{Name: "S. Porter", Email: "sam@example.com"}, 2, nil},
		"phone with a country":     {Order{Name: "S. Porter", Phone: "+1 (555) 010-0001"}, 2, nil},
		"one of two by business":   {Order{Name: "Sam Porter", Company: "Other Mart"}, 3, nil},
		"one of two by name only":  {Order{Name: "Sam Porter"}, 0, []int{2, 3}},
		"name, unknown business":   {Order{Name: "Rita Moss", Company: "New Place"}, 0, []int{4}},
		"email and phone disagree": {Order{Email: "sam@example.com", Phone: "5550100009"}, 0, []int{2, 4}},
		// Found in review: the same name with other contact details may be someone else.
		"business, other contacts": {Order{Name: "Bob Lee", Company: "Corner Mart", Email: "bob@example.com", Phone: "555-010-7777"}, 0, []int{2}},
		"name, other phone":        {Order{Name: "Rita Moss", Phone: "555-010-7777"}, 0, []int{4}},
		"email, new phone":         {Order{Name: "Sam Porter", Email: "sam@example.com", Phone: "555-010-7777"}, 2, nil},
		"phone, other email":       {Order{Phone: "555-010-0001", Email: "new@example.com"}, 0, []int{2}},
		"part of a name":           {Order{Name: "Porter"}, 0, []int{2, 3}},
		"nobody":                   {Order{Name: "Zed Zed", Company: "Zed"}, 0, nil},
		"blank":                    {Order{}, 0, nil},
	} {
		if m := c.Find(x.o); m.ID != x.id || !reflect.DeepEqual(m.Like, x.like) {
			t.Errorf("%s: %+v, want %d %v", name, m, x.id, x.like)
		}
	}
}

func TestMatchProduct(t *testing.T) {
	p := NewProducts([]Product{
		{ID: 1, Names: []string{"Glass Pipe"}, Codes: []string{"GP-1", "012345678905"}},
		{ID: 2, Names: []string{"Tray", "Tray Blue / Large"}, Codes: []string{"TR-B"}},
		{ID: 3, Names: []string{"Lighter"}, Codes: []string{"L-OLD"}, Inactive: true},
		{ID: 4, Names: []string{"Lighter"}, Codes: []string{"L-NEW"}},
		{ID: 5, Names: []string{"Grinder"}, Codes: []string{"G1"}},
		{ID: 6, Names: []string{"Grinder"}, Codes: []string{"G2"}},
		{ID: 7, Names: []string{"Mug"}, Codes: []string{"M-BLUE"}, OwnSKU: "M-BLUE"},
		{ID: 9, Names: []string{"A10 / DK19"}, Codes: []string{"A10-/-DK19"}, OwnSKU: "A10-/-DK19"},
		{ID: 8, Names: []string{"Vape 5"}, Codes: []string{"V5"}},
	})
	for name, x := range map[string]struct {
		l    Line
		id   int
		by   string
		like []int
	}{
		"SKU":                    {Line{Name: "Anything", SKU: "gp-1"}, 1, "SKU", nil},
		"barcode":                {Line{Name: "Anything", Barcode: "012345678905"}, 1, "barcode", nil},
		"barcode as SKU":         {Line{SKU: "012345678905"}, 1, "SKU", nil},
		"name and variant":       {Line{Name: "Tray - Blue / Large"}, 2, "name", nil},
		"one still sold":         {Line{Name: "lighter"}, 4, "name", nil},
		"SKU and barcode differ": {Line{Name: "x", SKU: "GP-1", Barcode: "TR-B"}, 0, "", []int{1, 2}},
		"name, another SKU":      {Line{Name: "Mug", SKU: "M-RED"}, 0, "", []int{7}},
		"name, no SKU":           {Line{Name: "Mug"}, 7, "name", nil},
		"5% isn't 5":             {Line{Name: "Vape 5%"}, 0, "", []int{8}},
		"spaces in a SKU":        {Line{Name: "A10 / DK19", SKU: "A10 / DK19"}, 9, "SKU", nil},
		"two alike":              {Line{Name: "Grinder"}, 0, "", []int{5, 6}},
		"near":                   {Line{Name: "Glass Pipe Mini"}, 0, "", []int{1}},
		"none":                   {Line{Name: "Incense"}, 0, "", nil},
	} {
		if m := p.Find(x.l); m.ID != x.id || m.By != x.by || !reflect.DeepEqual(m.Like, x.like) {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add("Name,Created at,Lineitem quantity,Lineitem name,Lineitem price\n#D1,2026-10-29,1,Tea,5.00")
	f.Fuzz(func(t *testing.T, s string) {
		r := csv.NewReader(strings.NewReader(s))
		r.FieldsPerRecord, r.LazyQuotes = -1, true
		all, err := r.ReadAll()
		if err != nil {
			return
		}
		var rows []Row
		for i, c := range all {
			rows = append(rows, Row{i + 1, c})
		}
		got, err := Read(rows, nil, "US")
		if err != nil {
			return
		}
		for _, o := range got.Orders {
			o.Settle()
			NewCustomers(nil).Find(o)
		}
	})
}
