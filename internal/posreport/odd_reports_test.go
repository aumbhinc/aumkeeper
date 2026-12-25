package posreport

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Reports in which a confident wrong total is easy to make: each has the
// sales, units and cost worked out by hand.
func TestReadOddReports(t *testing.T) {
	const none = -1 // no line has a cost
	for _, c := range []struct {
		name, file     string
		net, qty, cost int64
		days           string // first and last, "-" when not known
		caution        string // part of one; "" for none at all
		unsure, taxed  bool
		refused        string // part of the question to the owner instead
	}{
		{name: "refunds in a column of their own", days: "-", net: 3700, qty: 20_000, cost: none,
			file: `PLU NUMBER,DESCRIPTION,CUST,ITEMS,GROSS,REFUNDS,DISCOUNTS,% SALES
				00012345678905000,COLA 20OZ,10,12,24.00,2.00,1.00,60
				00049000001000000,WATER 1L,5,8,16.00,0.00,0.00,40
				TOTAL,,15,20,40.00,2.00,1.00,100`},
		{name: "negative returns, proven by the total less the tax", days: "261201 261202", net: 27_000, cost: none,
			file: `Day,Gross sales,Discounts,Returns,Taxes,Total sales
				2026-12-01,200.00,-10.00,-20.00,13.60,183.60
				2026-12-02,100.00,0.00,0.00,8.00,108.00`},
		{name: "returns that the gross sales leave out already", days: "261201 261201", net: 19_000, cost: none, unsure: true, caution: `"Returns" was not taken off`,
			file: `Day,Gross sales,Discounts,Returns,Taxes,Total sales
				2026-12-01,200.00,-10.00,-20.00,15.20,205.20`},
		{name: "a number of refunds is not an amount", days: "-", net: 2_350, qty: 12_000, cost: none, unsure: true, caution: `"Refunds" was not taken off`,
			file: `Item,Qty,Gross Sales,Discounts,Refunds
				Cola,12,24.50,1.00,2`},
		{name: "sales beside returns, net or not", days: "-", net: 3000, qty: 15_000, cost: none, unsure: true, caution: `"Return Amount" was not taken off`,
			file: `Item,Qty Sold,Qty Returned,Sales Amount,Return Amount
				Cola,10,2,20.00,4.00
				Chips,5,0,10.00,0.00`},
		{name: "the net quantity, not the one before returns", days: "-", net: 1600, qty: 8000, cost: none,
			file: `Item,Qty Sold,Qty Returned,Net Qty,Sales Amount,Return Amount,Net Amount
				Cola,10,2,8,20.00,4.00,16.00`},

		{name: "sales by kind of goods beside a total with tax", days: "261214 261215", net: 50_000, cost: none,
			file: `Date,Food Sales,Beverage Sales,Alcohol Sales,Tax,Total
				12/14/2026,100.00,50.00,50.00,16.00,216.00
				12/15/2026,200.00,60.00,40.00,24.00,324.00`},
		{name: "sales by kind of goods beside a total without the tax", days: "261214 261215", net: 50_000, cost: none,
			file: `Date,Food Sales,Beverage Sales,Tax,Total
				12/14/2026,150.00,50.00,16.00,200.00
				12/15/2026,200.00,100.00,24.00,300.00`},
		{name: "sales by kind of goods and no total", refused: "split over several columns",
			file: `Date,Fuel Sales,Inside Sales,Tax Collected
				12/14/2026,1000.00,500.00,40.00`},
		{name: "this week beside last week", days: "-", net: 700, qty: 3000, cost: none, unsure: true, caution: `more than one column named "Sales"`,
			file: `Item,Qty,Sales,Qty,Sales
				Cola,2,4.00,3,6.00
				Chips,1,3.00,2,6.00`},

		{name: "a weight is not money", days: "-", net: 4700, qty: 13_750, cost: none,
			file: `Item,Net Weight,Price,Amount
				Apples,10.5,2.00,21.00
				Beef,3.25,8.00,26.00`},
		{name: "gallons are not money", days: "-", net: 340_150, qty: 1_100_500, cost: none,
			file: `Product,Gross Gallons,Net Gallons,Amount
				Regular,1000.5,998.2,3001.50
				Diesel,100,99,400.00`},
		{name: "total gallons", days: "-", net: 340_150, qty: 1_100_500, cost: none,
			file: `Product,Total Gallons,Avg Price,Sales $
				Regular,1000.5,3.00,3001.50
				Diesel,100,4.00,400.00`},
		{name: "what the customer handed over is no sale", days: "261220 261220", net: 1500, qty: 1000, cost: none,
			file: `Date,Receipt,Item,Qty,Price,Discount,Amount Tendered
				12/20/2026,1,Hat,1,20.00,5.00,50.00`},

		{name: "a last row that adds up the others under any name", days: "-", net: 1500, qty: 6000, cost: none,
			file: `Item,Qty,Net Sales
				Cola,2,4.00
				Chips,3,9.00
				Tea,1,2.00
				Sum,6,15.00`},
		{name: "a total under another name, without a quantity or in the code column", days: "-", net: 900, qty: 5000, cost: none,
			file: `UPC,Item,Qty,Net Sales
				810000000001,Cola,2,4.00
				810000000002,Chips,3,5.00
				Sum,,,9.00`},
		{name: "one product and its sum", days: "-", net: 600, qty: 3000, cost: none,
			file: `Item,Qty,Net Sales
				Cola,3,6.00
				Sum,3,6.00`},
		{name: "few rows and one that comes to the others", days: "-", net: 500, qty: 3000, cost: 250, unsure: true, caution: `Row 4, "Lunch box", comes to as much as all the other rows`,
			file: `Item,Qty,Net Sales,Total Cost
				Cola,1,2.00,1.00
				Chips,2,3.00,1.50
				Lunch box,3,5.00,2.50`},
		{name: "total in a product's name, without the code the others have", days: "-", net: 1050, qty: 6000, cost: none, unsure: true, caution: `Row 4, "Total Protein Bar", was read as a total`,
			file: `UPC,Item,Qty,Net Sales
				810000000001,Cola,3,6.00
				810000000002,Chips,2,3.00
				,Total Protein Bar,4,11.96
				810000000004,Tea,1,1.50`},
		{name: "total in the name of what a receipt sold", days: "261213 261214", net: 1196, qty: 5000, cost: none,
			file: `Date,Receipt,Item,Qty,Net Sales
				12/13/2026,1,Mug,2,3.98
				12/13/2026,2,Pen,1,1.00
				12/14/2026,2,Total Wipes,1,4.98
				12/14/2026,3,Ham,1,2.00`},
		{name: "a check's own total on its rows", days: "261213 261214", net: 1400, qty: 7000, cost: none,
			file: `Date,Check,Item,Qty,Net Sales
				12/13/2026,1,Soup,2,4.00
				12/13/2026,1,Bread,1,3.00
				12/13/2026,1,Check Total,3,7.00
				12/14/2026,2,Tea,1,2.00
				12/14/2026,2,Check Total,1,2.00
				12/14/2026,3,Pie,2,4.00
				12/14/2026,3,Milk,1,1.00
				12/14/2026,3,Patio Total,,5.00`},
		{name: "subtotals with an average price", days: "-", net: 1900, qty: 8000, cost: none,
			file: `Item,Qty,Avg Price,Net Sales
				Drinks,,,
				Cola,3,2.00,6.00
				Tea,2,1.50,3.00
				Drinks Total,5,1.80,9.00
				Snacks,,,
				Chips,2,3.00,6.00
				Nuts,1,4.00,4.00
				Snacks Total,3,3.33,10.00`},
		{name: "months dated the first", days: "261001 261201", net: 60_000, cost: 30_000, unsure: true, caution: "stand for a whole month",
			file: `Date,Net Sales,Total Cost
				10/1/2026,100.00,50.00
				11/1/2026,200.00,100.00
				12/1/2026,300.00,150.00`},
		{name: "months dated the first, in days that the heading gives", days: "261101 261231", net: 50_000, cost: 25_000,
			file: `11/01/2026 - 12/31/2026
				Date,Net Sales,Total Cost
				11/1/2026,200.00,100.00
				12/1/2026,300.00,150.00`},
		{name: "weeks", days: "261107 261121", net: 60_000, cost: 30_000, unsure: true, caution: "stand for a whole week",
			file: `Date,Net Sales,Total Cost
				11/7/2026,100.00,50.00
				11/14/2026,200.00,100.00
				11/21/2026,300.00,150.00`},
		{name: "a week by its last day", days: "261107 261107", net: 10_000, cost: 5000, unsure: true, caution: "stand for a whole week",
			file: `Week Ending Date,Net Sales,Total Cost
				11/7/2026,100.00,50.00`},
		{name: "the same sale again with its day left out", days: "261201 261202", net: 500, qty: 2000, cost: none, unsure: true, caution: "2 rows without a date repeat the row above",
			file: `Date,Item,Qty,Net Sales
				12/01/2026,Cola,1,2.00
				,Cola,1,2.00
				12/02/2026,Tea,1,3.00
				,Tea,1,3.00`},
		{name: "all products first", days: "-", net: 90_000, qty: 30_000, cost: none,
			file: `Item,Qty,Net Sales
				All items,30,900.00
				Scarf,20,600.00
				Glove,5,200.00
				Hat,5,100.00`},
		{name: "a product that sells as much as the others, with the total below", days: "-", net: 3000, qty: 12_000, cost: none,
			file: `Item,Qty,Net Sales
				Cola,2,4.00
				Chips,3,9.00
				Tea,1,2.00
				Party tray,6,15.00
				Total,12,30.00`},
		{name: "each product's days, then the product without a day", days: "261201 261202", net: 1900, qty: 8000, cost: none,
			file: `Item,Date,Qty,Net Sales
				Cola,12/01/2026,2,4.00
				Cola,12/02/2026,3,6.00
				Cola,,5,10.00
				Chips,12/01/2026,1,3.00
				Chips,12/02/2026,2,6.00
				Chips,,3,9.00`},
		{name: "the day on its first row only, and the same product twice", days: "261201 261201", net: 800, qty: 4000, cost: none,
			file: `Date,Item,Qty,Net Sales
				12/01/2026,Cola,1,2.00
				,Cola,1,2.00
				,Cola,2,4.00`},
		{name: "a summary is not a list of products", refused: "no row under them is a sale",
			file: `Z Report
				Description,Count,Amount
				Gross Sales,40,500.00
				Discounts,3,-20.00
				Refunds,1,-10.00
				Net Sales,40,470.00
				Sales Tax,,37.60
				Cash,20,200.00
				Credit Card,20,307.60`},
		{name: "a summary under the products", days: "-", net: 5000, qty: 3000, cost: none,
			file: `Item,Qty,Amount
				Hat,2,40.00
				Cap,1,10.00
				Gross Sales,,50.00
				Discounts,,-5.00
				Net Sales,,45.00
				Tax,,3.60
				Total Collected,,48.60`},
		{name: "tax among the departments", days: "-", net: 15_000, qty: 15_000, cost: none,
			file: `Department,Qty,Amount
				Grocery,10,100.00
				Beer,5,50.00
				Sales Tax,,12.00
				Total,,162.00`},

		{name: "the total of the receipt on each of its rows", refused: "the total of the whole receipt",
			file: `Order ID,Date,Item,Qty,Total
				1,12/20/2026,Cola,2,10.00
				1,12/20/2026,Chips,1,10.00
				2,12/20/2026,Cola,1,7.00
				2,12/20/2026,Tea,1,7.00`},
		{name: "one price for everything proves nothing", days: "-", net: 600, qty: 6000, cost: none, taxed: true,
			file: `Order ID,Item,Qty,Total
				1,Cola,1,1.00
				1,Chips,1,1.00
				2,Cola,1,1.00
				2,Tea,1,1.00
				3,Cola,1,1.00
				3,Mug,1,1.00`},
		{name: "an order's amounts on its first row", days: "-", net: 7000, qty: 3000, cost: none, unsure: true, caution: `"Refunded Amount"`,
			file: `Name,Email,Subtotal,Shipping,Taxes,Total,Discount Amount,Refunded Amount,Lineitem quantity,Lineitem name,Lineitem price,Lineitem sku
				#1001,sam@example.com,50.00,5.00,4.00,59.00,5.00,0.00,1,Scarf,20.00,S1
				#1001,sam@example.com,,,,,,,1,Hat,35.00,H1
				#1002,kim@example.com,20.00,5.00,1.60,26.60,0.00,26.60,1,Scarf,20.00,S1`},
		{name: "a line item's price is for one", days: "-", net: 6000, qty: 3000, cost: none,
			file: `Order Number,Lineitem quantity,Lineitem name,Lineitem price
				7,3,Scarf,20.00`},

		{name: "stock on the shelf is not sales", refused: "on the shelf",
			file: `Item,SKU,On Hand,Unit Cost,Extended Cost,Unit Retail,Extended Retail
				Cola,C1,100,1.00,100.00,2.00,200.00`},
		{name: "a list of products", days: "-", net: 27_500, qty: 150_000, cost: 15_000, unsure: true, caution: `Nothing in the file says that "Quantity" is what was sold`,
			file: `Name,SKU,Category,Price,Cost,Quantity
				Cola,C1,Drinks,2.00,1.00,100
				Chips,C2,Snacks,1.50,1.00,50`},

		{name: "sales with the tax in them, or not", days: "-", net: 12_960, qty: 7000, cost: none, unsure: true, caution: `whether "Total sales" includes the tax`,
			file: `Product title,Net quantity,Total sales
				Scarf,5,108.00
				Glove,2,21.60`},
		{name: "two revenues", days: "-", net: 15_000, qty: 15_000, cost: 7000,
			file: `Product,SKU,Items sold,Revenue (including tax),Revenue,COGS,Gross profit,Margin (%),Tax
				Mug,M1,10,108.00,100.00,40.00,60.00,60.00%,8.00
				Cup,C1,5,54.00,50.00,30.00,20.00,40.00%,4.00`},
		{name: "quantities with and without voids", days: "-", net: 17_500, qty: 30_000, cost: none,
			file: `Menu Item,Avg Price,Item Qty (incl voids),Item Qty,Void Qty,Gross Amount (incl voids),Gross Amount,Void Amount,Discount Amount,Net Amount,Tax,% Sales
				Burger,10.00,12,10,2,120.00,100.00,20.00,5.00,95.00,7.60,54.3
				Fries,4.00,20,20,0,80.00,80.00,0.00,0.00,80.00,6.40,45.7`},
		{name: "a discount in percent", days: "-", net: 2500, qty: 3000, cost: none, unsure: true, caution: `"Discount %" was not taken off`,
			file: `Item,Qty Sold,Price,Discount %
				Hat,2,10.00,20%
				Cap,1,5.00,0%`},
		{name: "sales at retail are not a price", days: "-", net: 11_000, qty: 15_000, cost: 6400,
			file: `Department,Qty Sold,Retail Sales,Cost of Sales
				Beer,10,100.00,60.00
				Candy,5,10.00,4.00`},
		{name: "a price that may be the row's", days: "-", net: 1800, qty: 2000, cost: none, unsure: true, caution: `whether "Gross Price" is the price of one`,
			file: `Item,Qty,Gross Price,Discount Amount
				Burger,2,20.00,2.00`},
		{name: "a discount on the whole receipt", days: "261220 261220", net: 6000, qty: 4000, cost: none, unsure: true, caution: `"Order Discount" was not taken off`,
			file: `Receipt,Date,Item,Qty,Price,Order Discount
				1,12/20/2026,Hat,1,20.00,5.00
				1,12/20/2026,Cap,1,10.00,5.00
				2,12/20/2026,Hat,1,20.00,3.00
				2,12/20/2026,Tie,1,10.00,3.00`},
		{name: "a receipt's discount named only discount", days: "-", net: 6000, qty: 4000, cost: none, unsure: true, caution: `"Discount" was not taken off`,
			file: `Receipt,Item,Qty,Price,Discount
				1,Hat,1,20.00,5.00
				1,Cap,1,10.00,5.00
				2,Hat,1,20.00,3.00
				2,Tie,1,10.00,3.00`},
		{name: "rupees in either script", days: "-", net: 12_510_050, qty: 3000, cost: 9_005_000,
			file: `Item,Qty,Net Sales,Total Cost
				Dal,2,"Rs. 1,25,000.50","Rs 90,000.00"
				Tea,1,रू 100.00,50`},
		{name: "a row with an amount that isn't one", days: "-", net: 400, qty: 2000, cost: none, unsure: true, caution: "1 row could not be read",
			file: `Item,Qty,Net Sales
				Cola,2,4.00
				Chips,1,3.00?`},
		{name: "a cost that fits one unit and the whole line", days: "-", net: 3000, qty: 4000, cost: 900, unsure: true, caution: "Check it against a product you know",
			file: `Item,Qty,Sales,Cost
				Cola,2,20.00,6.00
				Chips,2,10.00,3.00`},

		{name: "a week's last day is not the only one", days: "-", net: 1300, qty: 5000, cost: 500,
			file: `Week ending 12/27/2026
				Item,Qty,Net Sales,Total Cost
				Cola,2,4.00,2.00
				Chips,3,9.00,3.00`},
		{name: "a date by itself may be when it was printed", days: "-", net: 1300, qty: 5000, cost: 500,
			file: `Corner Shop,12/28/2026
				Item,Qty,Net Sales,Total Cost
				Cola,2,4.00,2.00
				Chips,3,9.00,3.00`},
		{name: "the business date is the only day", days: "261220 261220", net: 400, qty: 2000, cost: none,
			file: `Business Date,12/20/2026
				Item,Qty,Net Sales
				Cola,2,4.00`},
		{name: "days without a sale are in the report too", days: "261213 261231", net: 1300, qty: 5000, cost: 500,
			file: `Sales by item 12/13/2026 - 12/31/2026
				Date,Item,Qty,Net Sales,Total Cost
				12/14/2026,Cola,2,4.00,2.00
				12/20/2026,Chips,3,9.00,3.00`},
		{name: "a table for each day", days: "261201 261202", net: 1900, qty: 8000, cost: none,
			file: `Date: 12/01/2026,,
				Item,Qty,Net Sales
				Cola,2,4.00
				Chips,1,3.00
				"Date: Dec 2, 2026",,
				Item,Qty,Net Sales
				Cola,3,6.00
				Chips,2,6.00
				Printed on 12/09/2026,,`},

		{name: "departments, then products", days: "-", net: 12_000, qty: 15_000, cost: 7000, caution: "Another table with sales starts on row 2",
			file: `Department Sales
				Department,Qty,Net Sales
				Beer,10,100.00
				Snacks,5,20.00
				Total,15,120.00
				,,
				Item,UPC,Qty,Net Sales,Total Cost
				Lager,012345678905,10,100.00,60.00
				Chips,049000000443,5,20.00,10.00
				Total,,15,120.00,70.00`},
		{name: "two shops", days: "-", net: 1300, qty: 6000, cost: 600, caution: `"Location" has 2 different values`,
			file: `Location,Item,Qty Sold,Net Sales,Total Cost
				North,Cola,2,4.00,2.00
				North,Chips,1,3.00,1.00
				North Total,,3,7.00,3.00
				South,Cola,3,6.00,3.00
				South Total,,3,6.00,3.00
				Total All Locations,,6,13.00,6.00`},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := Read([]byte(dedent(c.file)), usd)
			if c.refused != "" {
				var need *NeedColumns
				if !errors.As(err, &need) || !strings.Contains(need.Message, c.refused) {
					t.Fatalf("%v\n%s", err, show(r))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var net, qty int64
			cost := int64(none)
			for _, l := range r.Lines {
				net, qty = net+l.NetCents, qty+l.QtyMilli
				if l.CostCents != nil {
					cost = max(cost, 0) + *l.CostCents
				}
			}
			days := "-"
			if !r.From.IsZero() {
				days = r.From.Format("060102") + " " + r.To.Format("060102")
			}
			if net != c.net || qty != c.qty || cost != c.cost || days != c.days {
				t.Errorf("sales %d, units %d, cost %d, days %s; want %d, %d, %d, %s\n%s\ncolumns %v", net, qty, cost, days, c.net, c.qty, c.cost, c.days, show(r), r.Columns)
			}
			cautions := strings.Join(r.Cautions, "\n")
			if c.caution == "" && cautions != "" || !strings.Contains(cautions, c.caution) {
				t.Errorf("cautions %q, want %q", cautions, c.caution)
			}
			if r.Unsure != c.unsure || r.NetIncludesTax != c.taxed {
				t.Errorf("unsure %v, tax included %v", r.Unsure, r.NetIncludesTax)
			}
			keptAsRead(t, r)
		})
	}
}

// styled writes rows where =d, =m and =c are cells shown as a date, money
// and a code of twelve digits.
func styled(rows ...string) string {
	s := cells(rows...)
	for i, mark := range []string{"=d", "=m", "=c"} {
		s = strings.ReplaceAll(s, ` t="inlineStr"><is><t>`+mark, fmt.Sprintf(` s="%d"><is><t>`, i+1))
	}
	var b strings.Builder
	for i, part := range strings.Split(s, `"><is><t>`) {
		if i > 0 {
			end := strings.Index(part, "</t></is>")
			if strings.HasSuffix(b.String(), `t="inlineStr`) {
				b.WriteString(`"><is><t>`)
			} else {
				b.WriteString(`"><v>`)
				part = part[:end] + "</v>" + part[end+len("</t></is>"):]
			}
		}
		b.WriteString(part)
	}
	return b.String()
}

// Cells that Excel shows as dates and money are read as such; hidden rows
// and a second sheet of sales are mentioned.
func TestReadStyledWorkbook(t *testing.T) {
	book := workbook(t, map[string]string{
		"xl/workbook.xml": `<workbook xmlns:r="x"><sheets><sheet name="November" sheetId="1" r:id="a"/><sheet name="December" sheetId="2" r:id="b"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/>
			<Relationship Id="b" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/styles.xml": `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="m/d/yyyy\ h:mm"/><numFmt numFmtId="165" formatCode="&quot;$&quot;#,##0.00_);[Red]\(&quot;$&quot;#,##0.00\)"/><numFmt numFmtId="166" formatCode="000000000000"/></numFmts>` +
			`<cellXfs><xf numFmtId="0"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="166"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": strings.Replace(styled("Item sales", "From|=d46327|To|=d46333",
			"Date|UPC|Item|Qty|Net Sales|Total Cost",
			"=d46327.75|=c12345678905|Cola|~2|=m1234.5|=m600",
			"=d46330|=c49000000443|Chips|~-1|=m-2.25|=m-1",
			"||Total|~1|=m1232.25|=m599"), `<row r="5">`, `<row r="5" hidden="1">`, 1),
		"xl/worksheets/sheet2.xml": styled("Date|Item|Net Sales", "=d46357|Cola|=m4"),
	})
	r, err := Read(book, Options{Exponent: 2, Location: time.FixedZone("CT", -6*3600)})
	if err != nil {
		t.Fatal(err)
	}
	want := dedent(`items 261101 261107
		4|261101||012345678905|Cola||2000|123450|0|60000
		5|261104||049000000443|Chips||-1000|-225|0|-100
		out 6; stated 123225`)
	if got := show(r); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := strings.Join(r.Cautions, "\n"); !strings.Contains(got, "1 row is hidden") || !strings.Contains(got, `"December" looks like it has sales too`) {
		t.Errorf("cautions %q", got)
	}
}

// People's details in a product's or department's own text, and in a file
// whose first row is no heading, are not shown either.
func TestPeopleInOtherText(t *testing.T) {
	r, err := Read([]byte("Item,Dept,Qty,Net Sales\nGift card 4111 1111 1111 1111,Sent to sam@example.com,1,1.00\n"), usd)
	if err != nil || r.Lines[0].Name != "Gift card" || r.Lines[0].Category != "Sent to" {
		t.Errorf("%+v %v", r.Lines, err)
	}
	_, err = Read([]byte("sam@example.com,****1111,x\nTea,2,3.50\nMug,1,4.00\n"), usd)
	var need *NeedColumns
	if !errors.As(err, &need) || strings.Contains(strings.Join(need.Headers, " "), "1111") || strings.Contains(strings.Join(need.Headers, " "), "@") {
		t.Errorf("%v %+v", err, need)
	}
}
