package posreport

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/sheetimport"
)

var usd = Options{Exponent: 2}

// show writes what was read on a few lines: the kind and days, each line,
// the rows left out and the stated total.
func show(r Report) string {
	var b strings.Builder
	date := func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.Format("060102")
	}
	fmt.Fprintf(&b, "%s %s %s\n", r.Kind, date(r.From), date(r.To))
	for _, l := range r.Lines {
		cost := "?"
		if l.CostCents != nil {
			cost = fmt.Sprint(*l.CostCents)
		}
		fmt.Fprintf(&b, "%d|%s|%s|%s|%s|%s|%d|%d|%d|%s\n", l.Row, date(l.Date), l.Receipt, l.Code, l.Name, l.Category, l.QtyMilli, l.NetCents, l.TaxCents, cost)
	}
	var out []string
	for _, s := range r.Skipped {
		out = append(out, fmt.Sprint(s.Row))
	}
	stated := "none"
	if r.StatedNetCents != nil {
		stated = fmt.Sprint(*r.StatedNetCents)
	}
	fmt.Fprintf(&b, "out %s; stated %s", strings.Join(out, ","), stated)
	return b.String()
}

func dedent(s string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		out = append(out, strings.TrimSpace(l))
	}
	return strings.Join(out, "\n")
}

func TestReadLayouts(t *testing.T) {
	yes := true
	for _, c := range []struct {
		name, file, want string
		opt              *Options
		notes            []string // each is part of a note
		quiet            bool     // no notes at all
		ignored          []string
		taxed            bool
	}{
		{name: "titles, page headings, departments and a grand total", notes: []string{"12/01/2026 is December 1, 2026"},
			file: `Maple Corner Store,,,,,,,
				Item Sales Report,,,,,,,
				From 12/01/2026 To 12/07/2026,,,,,,,
				"Printed on 12/08/2026 9:14 AM",,,,,,,
				,,,,,,,
				UPC,Description,Dept,Qty Sold,Net Sales,Ext Cost,Profit,Margin %
				012345678905,Cola 12oz,Drinks,10,"$1,015.00",$700.00,$315.00,31.03%
				0049000001,Water,Drinks,2,$2.00,0.00,$2.00,100%
				,Drinks Total,,12,"$1,017.00",$700.00,,
				,,,,,,,
				Item Sales Report,,,,,,Page 2 of 2,
				UPC,Description,Dept,Qty Sold,Net Sales,Ext Cost,Profit,Margin %
				70070,Total Bran Cereal,Grocery,3,12.00,,,
				,Grocery Total,,3,12.00,,,
				Grand Total,,,15,"1,029.00",700.00,,
				*** End of report ***,,,,,,,`,
			want: `items 261201 261207
				7|-||012345678905|Cola 12oz|Drinks|10000|101500|0|70000
				8|-||0049000001|Water|Drinks|2000|200|0|?
				13|-||70070|Total Bran Cereal|Grocery|3000|1200|0|?
				out 9,11,12,14,15,16; stated 102900`,
			ignored: []string{"Profit", "Margin %"}},

		{name: "receipts with refunds, voids and people", quiet: true,
			file: `Trans #,Date/Time,Cashier,Customer Name,Card Number,Phone,Trans Type,Item #,Item Name,Quantity,Unit Price,Ext. Price,Tax,Unit Cost
				1001,12/13/2026 10:32 PM,Pat,Sam Doe,************1234,(555) 010-1234,Sale,501,Lighter,1,2.00,2.00,0.16,0.4567
				1001,12/13/2026 10:32 PM,Pat,Sam Doe,************1234,(555) 010-1234,Sale,501,Lighter,1,2.00,2.00,0.16,0.4567
				1002,12/14/2026 8:01 AM,Pat,,,,Refund,501,Lighter,1,2.00,2.00,0.16,0.4567
				1003,12/14/2026 8:05 AM,Pat,,,,Void,502,Gum,1,1.00,1.00,0.08,
				1004,12/14/2026 8:09 AM,Pat,,,,No Sale,,,0,,0.00,,
				1005,12/14/2026 8:15 AM,Pat,,,,Sale,503,Candy by weight,0.375,8.00,3.00,0.24,5.00
				1005,12/14/2026 8:15 AM,Pat,,,,Sale,,Sales Tax,1,,0.24,,`,
			want: `transactions 261213 261214
				2|261213|1001|501|Lighter||1000|200|16|46
				3|261213|1001|501|Lighter||1000|200|16|46
				4|261214|1002|501|Lighter||-1000|-200|-16|-46
				7|261214|1005|503|Candy by weight||375|300|24|188
				out 5,6,8; stated none`,
			ignored: []string{"Cashier", "Customer Name", "Card Number", "Phone"}},

		{name: "daily totals: gross, discounts, net, tax and total",
			file: `Date,Transactions,Gross Sales,Discounts,Net Sales,Tax,Total Sales,Cash,Credit Card,Tips
				2026-12-01,40,500.00,-20.00,480.00,38.40,518.40,200.00,318.40,5.00
				2026-12-02,0,0.00,0.00,0.00,0.00,0.00,0.00,0.00,0.00
				Total,40,500.00,-20.00,480.00,38.40,518.40,200.00,318.40,5.00`,
			want: `days 261201 261202
				2|261201|||||0|48000|3840|?
				3|261202|||||0|0|0|?
				out 4; stated 48000`,
			quiet: true, ignored: []string{"Transactions", "Cash", "Credit Card", "Tips"}},

		{name: "gross minus negative discounts, total sales with the tax in it",
			file: `Business Date,Gross Sales,Discount,Sales Tax,Total Sales
				12/01/2026,100.00,(10.00),7.20,97.20
				12/15/2026,50.00,(0.00),4.00,54.00`,
			want: `days 261201 261215
				2|261201|||||0|9000|720|?
				3|261215|||||0|5000|400|?
				out ; stated none`,
			notes: []string{`"Gross Sales" minus "Discount"`}},

		{name: "quantity times price, weights and three-decimal fuel prices",
			file: `SKU,Product,Units,Price
				A-1,Regular fuel,10.123,3.459
				A-2,Bulk nuts,-0.500,7.99`,
			want: `items - -
				2|-||A-1|Regular fuel||10123|3502|0|?
				3|-||A-2|Bulk nuts||-500|-400|0|?
				out ; stated none`,
			notes: []string{`"Units" times "Price"`}},

		{name: "total minus two taxes", opt: &Options{Exponent: 2},
			file: `Date,State Tax,City Tax,Grand Total
				12/20/2026,4.00,1.00,55.00
				12/21/2026,0.40,0.10,5.50
				,,,60.50`,
			want: `days 261220 261221
				2|261220|||||0|5000|500|?
				3|261221|||||0|500|50|?
				out 4; stated 6050`,
			notes: []string{`"Grand Total" minus the tax`}},

		{name: "only a total", taxed: true,
			file: `Item,Qty,Total
				Hat,2,21.60
				Total,2,21.60`,
			want: `items - -
				2|-|||Hat||2000|2160|0|?
				out 3; stated 2160`,
			notes: []string{"include any tax"}},

		{name: "sold is negative, as in a list of stock movements",
			file: `Item,Qty,Sales
				A,-1,5.00
				B,-3,6.00
				C,2,-6.00`,
			want: `items - -
				2|-|||A||1000|500|0|?
				3|-|||B||3000|600|0|?
				4|-|||C||-2000|-600|0|?
				out ; stated none`,
			notes: []string{"turned around"}},

		{name: "one row for each receipt",
			file: `Receipt #,Date,Total,Tax
				1,12/20/2026,10.80,0.80
				2,12/20/2026,5.40,.40
				Total,,16.20,1.20`,
			want: `days 261220 261220
				2|261220|1||||0|1000|80|?
				3|261220|2||||0|500|40|?
				out 4; stated 1500`,
			notes: []string{"one row for each receipt"}},

		{name: "a total row that differs, subtotals without the word, a report date",
			file: `Date Range:,12/01/2026 - 12/27/2026
				Report Date:,12/28/2026
				Department,Item,Qty,Net Sales
				Drinks,Cola,2,3.00
				Drinks,Tea,1,2.00
				Drinks,,3,5.00
				Food,Ham,1,4.00
				Food,,1,4.00
				,,4,9.50`,
			want: `items 261201 261227
				4|-|||Cola|Drinks|2000|300|0|?
				5|-|||Tea|Drinks|1000|200|0|?
				7|-|||Ham|Food|1000|400|0|?
				out 6,8,9; stated 950`},

		{name: "products named Total, and the total of a heading",
			file: `Item,Qty,Net Sales
				Care,,
				Colgate Total,1,4.99
				Care Total,1,4.99
				Food,,
				Total Bran Cereal,1,3.99
				Food Total,1,3.99`, quiet: true,
			want: `items - -
				3|-|||Colgate Total||1000|499|0|?
				6|-|||Total Bran Cereal||1000|399|0|?
				out 2,4,5,7; stated none`},

		{name: "a total that equals quantity times price is before tax",
			file: `Item,Qty,Price,Total
				Hat,2,10.80,21.60
				Cap,3,5.00,14.00`,
			want: `items - -
				2|-|||Hat||2000|2160|0|?
				3|-|||Cap||3000|1400|0|?
				out ; stated none`},

		{name: "decimal commas, semicolons and day first",
			file: `Datum report;;;;
				Date;Item Name;Qty;Amount;Cost
				31.12.2026;Tee;2;1.234,50;800,00 EUR
				01.02.2026;Kaffee;1,5;"3,00 €";2,00
				02.02.2026;Tasse;-1;-3,00;`,
			want: `items 260201 261231
				3|261231|||Tee||2000|123450|0|80000
				4|260201|||Kaffee||1500|300|0|200
				5|260202|||Tasse||-1000|-300|0|?
				out ; stated none`,
			notes: []string{"comma before the cents"}},

		{name: "ways of writing money",
			file: `Item Description,Qty,Net Amount
				A,1,"USD 1,234.56"
				B,1,(12.34)
				C,1,-12.34
				D,1,12.34-
				E,1,12.34 CR
				F,1,-$12.34
				G,1,$(12.34)
				H,1,"Rs. 12,34,567.80"
				I,1,"12,34"
				J,1,$ -
				K,1,#FORMULA!
				Coupon,1,-1.00`,
			want: `items - -
				2|-|||A||1000|123456|0|?
				3|-|||B||-1000|-1234|0|?
				4|-|||C||-1000|-1234|0|?
				5|-|||D||-1000|-1234|0|?
				6|-|||E||-1000|-1234|0|?
				7|-|||F||-1000|-1234|0|?
				8|-|||G||-1000|-1234|0|?
				9|-|||H||1000|123456780|0|?
				11|-|||J||1000|0|0|?
				13|-|||Coupon||1000|-100|0|?
				out 10,12; stated none`},

		{name: "run-together headings, unit cost by the profit column", quiet: true,
			file: `STORENAME,ITEMNO,ITEMDESC,QTYSOLD,EXTPRICE,COST,PROFIT,LASTCOST,ONHAND
				1,00042,Mug,4,40.00,9.00,4.00,8.50,12`,
			want: `items - -
				2|-||00042|Mug||4000|4000|0|3600
				out ; stated none`,
			ignored: []string{"STORENAME", "PROFIT", "LASTCOST", "ONHAND"}},

		{name: "cost of one unit or of the line, by what is believable",
			file: `PLU,Name,Quantity,Sales,Cost
				11,Mug,10,40.00,25.00
				12,Cup,20,40.00,30.00`,
			want: `items - -
				2|-||11|Mug||10000|4000|0|2500
				3|-||12|Cup||20000|4000|0|3000
				out ; stated none`,
			notes: []string{"the cost of the whole line"}},

		{name: "headings on two rows, departments on their own rows",
			file: `,,Qty,Net,
				PLU,Item,Sold,Sales,% of Sales
				Department: Snacks,,,,
				5,Chips,2,3.00,60
				6,Nuts,1,2.00,40
				,Total,3,5.00,
				Department: Drinks,,,,
				7,Cola,1,2.00,100
				,Total,1,2.00,
				,Total,4,7.00,`,
			want: `items - -
				4|-||5|Chips|Snacks|2000|300|0|?
				5|-||6|Nuts|Snacks|1000|200|0|?
				8|-||7|Cola|Drinks|1000|200|0|?
				out 3,6,7,9,10; stated 700`,
			notes: []string{"headings between the rows"}},

		{name: "an order export that repeats the order's amounts on each line",
			file: `Order Number,Created At,Email,Billing Name,Product Title,SKU,Quantity,Item Price,Subtotal,Taxes,Total
				77,2026-12-02 01:30:00 UTC,a@example.com,Sam,Scarf,S1,1,20.00,50.00,4.00,54.00
				77,2026-12-02 01:30:00 UTC,a@example.com,Sam,Glove,S2,2,15.00,50.00,4.00,54.00`,
			opt: &Options{Exponent: 2, Location: time.FixedZone("CT", -6*3600)},
			want: `transactions 261201 261201
				2|261201|77|S1|Scarf||1000|2000|400|?
				3|261201|77|S2|Glove||2000|3000|400|?
				out ; stated none`,
			notes:   []string{`"Quantity" times "Item Price"`},
			ignored: []string{"Email", "Billing Name", "Subtotal"}},

		{name: "departments only, then a table of payments",
			file: `Dept,Units,Total Sales
				Tobacco,10,90.00
				Snacks,5,10.00
				Total,15,100.00
				,,
				Tender,Count,Amount
				Cash,4,60.00
				Card,2,48.00`,
			want: `items - -
				2|-||||Tobacco|10000|9000|0|?
				3|-||||Snacks|5000|1000|0|?
				out 4,6,7,8; stated 10000`,
			notes: []string{"Another table starts on row 6", "each department"}},

		{name: "barcodes a spreadsheet cut short, formulas as text",
			file: `Barcode,Item Name,Qty,Net Sales
				1.23457E+11,"=HYPERLINK(""x"")",1,1.00
				2.4E+10,,1,2.00
				'000123,@SUM(A1),1,+3.00`,
			want: `items - -
				2|-|||=HYPERLINK("x")||1000|100|0|?
				3|-|||||1000|200|0|?
				4|-||000123|@SUM(A1)||1000|300|0|?
				out ; stated none`,
			notes: []string{"2 barcodes were cut short"}},

		{name: "dates that could be either",
			file: `Date,Item,Net Sales
				03/04/2026,Tea,1.00
				05/04/2026,Tea,1.00`,
			want: `items 260304 260504
				2|260304|||Tea||0|100|0|?
				3|260504|||Tea||0|100|0|?
				out ; stated none`,
			notes: []string{"03/04/2026 is March 4, 2026"}},

		{name: "dates the owner says are day first", opt: &Options{Exponent: 2, DayFirst: &yes}, quiet: true,
			file: `Date,Item,Net Sales
				03/04/2026,Tea,1.00`,
			want: `items 260403 260403
				2|260403|||Tea||0|100|0|?
				out ; stated none`},

		{name: "a currency without decimals", opt: &Options{}, quiet: true,
			file: `Item,Qty,Net Sales
				Tea,1,"1,500"`,
			want: `items - -
				2|-|||Tea||1000|1500|0|?
				out ; stated none`},

		{name: "a currency with three decimals", opt: &Options{Exponent: 3}, quiet: true,
			file: `Item,Qty,Net Sales
				Tea,1,1.500
				Mug,1,KWD 0.250`,
			want: `items - -
				2|-|||Tea||1000|1500|0|?
				3|-|||Mug||1000|250|0|?
				out ; stated none`},

		{name: "status and rows with a value too many",
			file: `Receipt No,Status,Item,Qty,Net Sales
				1,Completed,Tea,1,1.00
				2,Voided,Tea,1,1.00
				3,Refunded,Tea,1,1.00
				4,Completed,Tea,1,1,234.00
				5,Completed,Tea,1,5.00`,
			want: `transactions - -
				2|-|1||Tea||1000|100|0|?
				6|-|5||Tea||1000|500|0|?
				out 3,4,5; stated none`, notes: []string{"1 row could not be read"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			opt := usd
			if c.opt != nil {
				opt = *c.opt
			}
			r, err := Read([]byte(dedent(c.file)), opt)
			if err != nil {
				t.Fatalf("%v %+v", err, err)
			}
			if got, want := show(r), dedent(c.want); got != want {
				t.Errorf("got\n%s\nwant\n%s\ncolumns %v", got, want, r.Columns)
			}
			notes := strings.Join(append(r.Notes, r.Cautions...), "\n")
			for _, n := range c.notes {
				if !strings.Contains(notes, n) {
					t.Errorf("no note %q in\n%s", n, notes)
				}
			}
			if c.quiet && notes != "" {
				t.Errorf("notes: %s", notes)
			}
			if c.ignored != nil && !slices.Equal(r.Ignored, c.ignored) {
				t.Errorf("ignored %q, want %q", r.Ignored, c.ignored)
			}
			if r.NetIncludesTax != c.taxed {
				t.Errorf("NetIncludesTax %v", r.NetIncludesTax)
			}
		})
	}
}

// The same words mean the same whoever wrote them, and what looks like
// sales or cost but isn't is left alone.
func TestHeadings(t *testing.T) {
	for want, headings := range map[Field]string{
		FieldCode:     "UPC|UPC Code|Barcode|Bar Code|PLU|PLU #|Scan Code|SKU|Item #|Item Number|ItemID|Stock Code|GTIN|EAN|Item Lookup Code|U.P.C.",
		FieldName:     "Item|Description|Item Name|Item Description|Product|ProductName|Desc|ITEMDESC|PLU Description",
		FieldCategory: "Dept|Department|Category|Dept Name|Product Group|Item Type|Category Name",
		FieldQty:      "Qty|Qty Sold|Quantity|Quantity Sold|Units|Units Sold|Items Sold|Sales Qty|QTY_SOLD|# Sold|Net Qty",
		FieldPrice:    "Price|Unit Price|Item Price|Selling Price|Unit Retail|Price ($)",
		FieldNet:      "Net Sales|Net Amount|NetSales|Ext. Price|Ext Price|Extended Price|Total Sales|Amount|Sales|Sales ($)|Line Total|Subtotal|Sub-Total|Sales excl. tax|Net|Sale Amount|Total Price|Sales Before Tax|$ Sold",
		FieldGross:    "Gross Sales|Gross|Gross Amount|GROSSSALES|Sales before discounts",
		FieldDiscount: "Discount|Discounts|Discount Amount|Disc.|Total Discount|Coupons",
		FieldTax:      "Tax|Sales Tax|Tax Amount|Total Tax|VAT|Tax 1|City Tax|Tax Collected",
		FieldTotal:    "Total|Grand Total|Total with tax|Total incl. tax|Total Collected|Total Amount",
		FieldCost:     "Ext Cost|Total Cost|Extended Cost|COGS|Cost of Goods Sold|Cost|Cost Total",
		FieldUnitCost: "Unit Cost|Cost Each|Item Cost|Average Cost|Cost per unit",
		FieldDate:     "Date|Sale Date|Business Date|Date/Time|TransDate|Transaction Date|Created at|Day",
		FieldReceipt:  "Receipt|Receipt #|Trans #|Transaction ID|Ticket Number|Invoice No.|Order Number|TransNo|Sale ID|Check #",
		FieldType:     "Type|Trans Type|Transaction Type|Sale Type|Status|Void|Refund",
		"private":     "Card Number|Customer|Customer Name|Cashier|Clerk|Phone|Email|E-mail|Employee|Last 4|First Name|Sold By|Server|Account #|Loyalty ID|Ship Address",
		"": "Margin|Margin %|Gross Margin|Gross Profit|Profit|Net Profit|Profit %|% of Sales|Last Cost|Last Price|On Hand|Qty on Hand|In Stock|Markup|GP%|Discount %|Tax Rate|Taxable Sales|Tax Code|" +
			"Transactions|Transaction Count|Customer Count|Avg Ticket|Average Sale|Cost %|Sales Last Year|Reorder Qty|Min Qty|Tips|Cash|Credit Card|Check|Tender|Payment Type|Refund Amount|Returns Total|Qty Returned|Expiration Date|Register|Store #|Time|Line #|Unit|Vendor Item Number|Notes",
	} {
		for _, h := range strings.Split(headings, "|") {
			got, best := Field(""), 0
			c := classify(h)
			for _, m := range c.may {
				if m.score > best {
					got, best = m.field, m.score
				}
			}
			if c.private {
				got = "private"
			}
			if h == "Customer Count" || h == "Credit Card" {
				want = "private" // not read either way
			}
			if got != want {
				t.Errorf("%q is %q (%d), want %q", h, got, best, want)
			}
			if h == "Customer Count" || h == "Credit Card" {
				want = ""
			}
		}
	}
}

// Nothing of people's details reaches a line, even without a telling
// heading or when the owner points at the column.
func TestPrivateColumnsStayOut(t *testing.T) {
	file := dedent(`Receipt,Name,Description,Reference,Clerk,Qty,Amount,Email
		1,Sam Doe,Tea,4111 1111 1111 1111,Pat,1,1.00,sam@example.com
		2,Kim Roe,Tea 5500005555555559,****4242,Pat,1,1.00,kim@example.com
		3,Kim Roe,VISA ************4242,,Pat,1,2.00,`)
	for _, opt := range []Options{usd, {Exponent: 2, Columns: map[Field]int{FieldName: 4, FieldCategory: 7}}, {Exponent: 2, Columns: map[Field]int{FieldReceipt: 3}}} {
		r, err := Read([]byte(file), opt)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprintf("%+v", r)
		for _, s := range []string{"Sam", "Kim", "Pat", "4111", "4242", "55000", "example.com"} {
			if strings.Contains(got, s) {
				t.Errorf("%v: %q in %s", opt.Columns, s, got)
			}
		}
	}
	// An orders export has the customer's name in a column named only Name.
	r, err := Read([]byte("Order,Name,Email,Total\n1,Sam Doe,sam@example.com,5.00\n"), Options{Exponent: 2, Columns: map[Field]int{FieldDate: -1}})
	var need *NeedColumns
	if !errors.As(err, &need) || need.Problem != NoProduct {
		t.Errorf("%v %+v", err, r)
	}
}

func TestReadAsksForColumns(t *testing.T) {
	for _, c := range []struct {
		file    string
		problem Problem
		headers string
		answer  map[Field]int
		net     int64
	}{
		{"Item,UPC,On Hand,Last Cost\nTea,123,4,1.00\n", NoSales, "Item|UPC|On Hand|Last Cost", map[Field]int{FieldNet: 3}, 100},
		{"Artikel,Menge,Umsatz\nTee,2,3.50\n", NoHeadings, "Artikel|Menge|Umsatz", map[Field]int{FieldName: 0, FieldQty: 1, FieldNet: 2}, 350},
		{"Tea,2,3.50\nMug,1,4.00\n", NoHeadings, "Column 1|Column 2|Column 3", map[Field]int{FieldName: 0, FieldNet: 2}, 750},
		{"Hour,Net Sales\n9 AM,2.00\n", NoProduct, "Hour|Net Sales", map[Field]int{FieldCategory: 0}, 200},
		{"Item,Qty,Net Sales\nTea,0,0\n", NoRows, "Item|Qty|Net Sales", nil, 0},
		{"Item,Qty,Net Sales\n", NoRows, "Item|Qty|Net Sales", nil, 0},
	} {
		_, err := Read([]byte(c.file), usd)
		var need *NeedColumns
		if !errors.As(err, &need) {
			t.Errorf("%q: %v", c.file, err)
			continue
		}
		if need.Problem != c.problem || strings.Join(need.Headers, "|") != c.headers || need.Message == "" {
			t.Errorf("%q: %+v", c.file, need)
		}
		if c.answer == nil {
			continue
		}
		r, err := Read([]byte(c.file), Options{Exponent: 2, Columns: c.answer})
		sum := int64(0)
		for _, l := range r.Lines {
			sum += l.NetCents
		}
		if err != nil || sum != c.net {
			t.Errorf("%q with %v: %d, %v", c.file, c.answer, sum, err)
		}
	}
	if _, err := Read(nil, usd); !errors.Is(err, sheetimport.ErrUnreadable) {
		t.Errorf("empty file: %v", err)
	}
	if _, err := Read([]byte("Item,Net Sales\nTea,1\n"), Options{Exponent: 2, Sheet: "May"}); !errors.Is(err, ErrNoSheet) {
		t.Errorf("no such sheet: %v", err)
	}
	if _, err := Read([]byte("Item,Net Sales\nTea,1\n"), Options{Exponent: 9}); err == nil {
		t.Error("nine decimals")
	}
	// A column that isn't there is said, not used.
	r, err := Read([]byte("Item,Net Sales\nTea,1\n"), Options{Exponent: 2, Columns: map[Field]int{FieldCost: 40, FieldName: math.MaxInt}})
	if err != nil || len(r.Notes) != 2 {
		t.Errorf("%v %v", r.Notes, err)
	}
}

func workbook(t testing.TB, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range parts {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// cells writes worksheet rows: a cell that starts with ~ is a number.
func cells(rows ...string) string {
	var b strings.Builder
	b.WriteString("<worksheet><sheetData>")
	for i, r := range rows {
		fmt.Fprintf(&b, `<row r="%d">`, i+1)
		for j, c := range strings.Split(r, "|") {
			if c == "" {
				continue
			}
			ref := fmt.Sprintf("%c%d", 'A'+j, i+1)
			if v, ok := strings.CutPrefix(c, "~"); ok {
				fmt.Fprintf(&b, `<c r="%s"><v>%s</v></c>`, ref, v)
			} else {
				fmt.Fprintf(&b, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, c)
			}
		}
		b.WriteString("</row>")
	}
	return b.String() + "</sheetData></worksheet>"
}

func shop(t testing.TB) []byte {
	return workbook(t, map[string]string{
		"xl/workbook.xml": `<workbook xmlns:r="x"><sheets><sheet name="About" sheetId="1" r:id="a"/><sheet name="Items" sheetId="2" r:id="b"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/>
			<Relationship Id="b" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": cells("Hill Street Deli", "Made for the owner"),
		"xl/worksheets/sheet2.xml": cells("Hill Street Deli", "From|~46357|To|~46363",
			"Date|UPC|Item Name|Qty Sold|Net Sales|Total Cost",
			"~46357.4375|~12345678905|Ham roll|~3|~14.999999999999998|~6.3",
			"~46358|00123|Soup|~1.5|~7.125|~0",
			"~46358|~1234567890123456789|Tea|~1|~2|",
			"|||~5.5|~24.13|~6.3"),
	})
}

func TestReadWorkbook(t *testing.T) {
	r, err := Read(shop(t), usd)
	if err != nil {
		t.Fatal(err)
	}
	// The heading covers a week, the rows two days of it.
	want := dedent(`items 261201 261207
		4|261201||12345678905|Ham roll||3000|1500|0|630
		5|261202||00123|Soup||1500|713|0|?
		6|261202|||Tea||1000|200|0|?
		out 7; stated 2413`)
	if got := show(r); got != want || r.Sheet != "Items" {
		t.Errorf("%s: got\n%s\nwant\n%s", r.Sheet, got, want)
	}
	if notes := strings.Join(append(r.Notes, r.Cautions...), "\n"); !strings.Contains(notes, `Only "Items" was read`) || !strings.Contains(notes, "1 barcode was cut short") {
		t.Error(notes)
	}
	var need *NeedColumns
	if _, err := Read(shop(t), Options{Exponent: 2, Sheet: "About"}); !errors.As(err, &need) || need.Sheet != "About" {
		t.Errorf("%v", err)
	}
}

func TestNumbersAreExact(t *testing.T) {
	for _, c := range []struct {
		n     string
		by    int64
		scale int
		want  int64
		ok    bool
	}{
		{"1.005", 1, 0, 101, true}, {"-1.005", 1, 0, -101, true}, {"1.0049999999", 1, 0, 100, true},
		{"0.1", 3000, 3, 30, true}, {"3.459", 10123, 3, 3502, true}, {"999999999999.99", 1, 0, 0, false},
		{"99999999999.99", 1, 0, 9999999999999, true}, {"99999999999.99", 9_000_000_000_000, 3, 0, false}, {"0", -5, 0, 0, true},
	} {
		n, how := readNumber(c.n, false, false)
		got, ok := times(n, c.by, c.scale, 2)
		if how != good || got != c.want || ok != c.ok {
			t.Errorf("%s x %d: %d %v, want %d %v", c.n, c.by, got, ok, c.want, c.ok)
		}
	}
	for _, s := range []string{"1.2.3", "12,34", "1,2345", "abc", "SKU123", "12%", "1.5K", "3M", "1 2", "--5-x", "(5", "5)", "1e5", ".", ",", "$", "1,,000", "9999999999999"} {
		if n, how := readNumber(s, false, false); how == good {
			t.Errorf("%q was read as %v", s, n)
		}
	}
}

func TestReadDate(t *testing.T) {
	ct := time.FixedZone("CT", -6*3600)
	for s, want := range map[string]string{
		"12/31/2026": "2026-12-31", "12/1/26": "2026-12-01", "2026-12-31": "2026-12-31", "2026/1/2": "2026-01-02", "20261231": "2026-12-31",
		"Dec 1, 2026": "2026-12-01", "December 1st, 2026": "2026-12-01", "1 Dec 2026": "2026-12-01", "01-Dec-26": "2026-12-01", "Tue, Dec 1 2026": "2026-12-01",
		"Tuesday, December 1, 2026 9:05 AM": "2026-12-01", "12-31-2026 23:59:59": "2026-12-31", "2026-12-01T03:00:00Z": "2026-11-30", "2026-12-01T03:00:00-06:00": "2026-12-01",
		"46357": "2026-12-01", "46357.99": "2026-12-01", "31/12/2026": "2026-12-31", "02/29/2026": "", "13/13/2026": "", "12/1": "", "hello": "", "12/01/2026 - 12/07/2026": "",
		"1001": "", "99999": "", "2026-13-01": "", "012345678905": "", "555-010-1234": "",
	} {
		got := ""
		if d, ok := readDate(s, ct); ok {
			if v, ok := d.at(false, ct); ok {
				got = v.Format(time.DateOnly)
			}
		}
		if got != want {
			t.Errorf("%q is %q, want %q", s, got, want)
		}
	}
}

// Ten thousand rows are read in well under a second.
func TestReadLargeFile(t *testing.T) {
	var b strings.Builder
	b.WriteString("Receipt,Date,UPC,Item Name,Dept,Qty,Price,Discount,Tax,Total,Cost\n")
	for i := range 10_000 {
		fmt.Fprintf(&b, "%d,12/%02d/2026 10:15 AM,%012d,Total item %d,Dept %d,2,3.50,0.50,0.52,7.02,2.10\n", i/3, 1+i%28, i, i, i%40)
	}
	began := time.Now()
	r, err := Read([]byte(b.String()), usd)
	took := time.Since(began)
	if err != nil || len(r.Lines) != 10_000 || r.Lines[9].NetCents != 650 {
		t.Fatalf("%d lines, %v", len(r.Lines), err)
	}
	if t.Logf("%v", took); took > 5*time.Second { // room for a busy machine and -race
		t.Errorf("took %v", took)
	}
	// Two hundred columns of headings on every row.
	wide := strings.Repeat("Net Sales,Item,Qty,Department Name,", 50) + "x\n"
	began = time.Now()
	Read([]byte(wide+strings.Repeat(strings.ToLower(wide)+strings.Repeat("Unit Price,Item,", 100)+"\n", 1200)), usd)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("headings on every row took %v", took)
	}
}

func FuzzRead(f *testing.F) {
	for _, s := range []string{
		"Item,Qty,Net Sales\nTea,1,1.00\nTotal,1,1.00\n",
		"Date;Amount;Cost\n31.12.2026;1.234,50;-\n",
		"Trans #,Type,UPC,Price,Qty,Tax,Total\n1,Refund,1.2E+11,$5.00,1,,(5.00)\n",
		"From 12/01/2026 To 12/07/2026\nDept,Units,Total Sales\nDepartment: A\n,,5\nSub Total,,5\n",
		",Net\nItem,Sales\n=1+1,99999999999999999999\n\"a\nb\",1,2,3\n",
	} {
		f.Add([]byte(s), uint8(2), int8(0), false)
	}
	f.Add(shop(f), uint8(2), int8(-1), true)
	f.Fuzz(func(t *testing.T, data []byte, exp uint8, col int8, first bool) {
		opt := Options{Exponent: int(exp % 4), DayFirst: &first}
		if col != 0 {
			opt.Columns = map[Field]int{FieldNet: int(col), FieldCost: int(col) / 2, FieldQty: int(col) / 3}
		}
		r, err := Read(data, opt)
		if err != nil {
			return
		}
		last := 0
		for _, l := range r.Lines {
			if l.Row <= last {
				t.Fatalf("row %d after %d", l.Row, last)
			}
			if last = l.Row; abs(l.NetCents) > 2*maxAmount || abs(l.QtyMilli) > maxAmount {
				t.Fatalf("%+v", l)
			}
			if l.CostCents != nil && *l.CostCents == 0 {
				t.Fatal("a cost of nothing")
			}
		}
		if len(r.Lines) == 0 || r.From.After(r.To) {
			t.Fatalf("%+v", r)
		}
	})
}
