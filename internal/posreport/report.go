// Package posreport reads the sales reports that other registers make and
// works out what they mean for the owner (#1677). It knows no vendor by
// name: columns are found by what they hold. It has no database and keeps
// nothing. The caller brings the catalog and the expenses.
//
// Money is in whole cents of the business's own currency, quantities in
// thousandths, so weighed goods and fuel stay exact.
package posreport

import "time"

// Kind is what one row of a report stands for.
type Kind string

const (
	// ItemSales has one row for each product, summed over the report's days.
	ItemSales Kind = "items"
	// Transactions has one row for each product on each receipt.
	Transactions Kind = "transactions"
	// DailyTotals has one row for each day (or shift) and no products.
	DailyTotals Kind = "days"
)

// Field is what a column of a report can hold.
type Field string

const (
	FieldDate     Field = "date"
	FieldReceipt  Field = "receipt"
	FieldCode     Field = "code" // barcode, UPC, PLU or SKU
	FieldName     Field = "name"
	FieldCategory Field = "category"
	FieldQty      Field = "quantity"
	FieldPrice    Field = "unit price"
	FieldNet      Field = "net sales"   // after discounts, before tax
	FieldGross    Field = "gross sales" // before discounts, before tax
	FieldDiscount Field = "discount"
	FieldTax      Field = "tax"
	FieldTotal    Field = "total with tax"
	FieldCost     Field = "total cost"
	FieldUnitCost Field = "unit cost"
	FieldType     Field = "type" // sale, refund, void
)

// Line is one row that counts as sales. A refund has a negative quantity
// and amount.
type Line struct {
	Row      int       // row or line number in the file, from 1
	Date     time.Time // zero when the row has no date
	Receipt  string
	Code     string
	Name     string
	Category string
	QtyMilli int64 // 1000 is one unit; 0 when the report has no quantity
	NetCents int64 // sales after discounts, before tax
	TaxCents int64
	// CostCents is the cost of the whole line when the report gives one.
	CostCents *int64
	// Rows is how many of the file's rows a kept line sums up; 0 is one.
	Rows int
}

// Skipped is a row that was left out, with the reason in the owner's words.
type Skipped struct {
	Row    int
	Reason string
}

// Column says which of the file's columns was read as what.
type Column struct {
	Field  Field
	Header string
	Index  int // from 0
}

// Report is what was read from one file.
type Report struct {
	Kind    Kind
	Sheet   string // worksheet name, "" for a CSV file
	Columns []Column
	Ignored []string // headers that were not used
	// From and To are the first and last day in the rows, or the dates in
	// the report's heading. Zero when the file has none.
	From, To time.Time
	Lines    []Line
	Skipped  []Skipped
	// NetIncludesTax: the file has only a total with tax and no tax column,
	// so the sales figures hold the tax too.
	NetIncludesTax bool
	// StatedNetCents is the report's own total row, when it has one, to
	// compare with the lines.
	StatedNetCents *int64
	Notes          []string // what the owner should know about how it was read
	// Cautions are for what may make the figures wrong. They belong beside
	// the figures, not under them.
	Cautions []string
	// Unsure: one of the cautions could make a profit look better than it
	// was, so no net profit may be given.
	Unsure bool
	// BeforeDiscounts: the file has no discounts, so none are taken off.
	BeforeDiscounts bool
	// TaxUnclear: the file doesn't say whether the sales hold the tax.
	TaxUnclear bool
}

// Options are the owner's answers when the file alone doesn't settle it.
type Options struct {
	Columns  map[Field]int // column by field, from 0; overrides the guess
	DayFirst *bool         // 03/04 is 3 April; nil lets the file decide
	Sheet    string        // worksheet to read; "" picks the first that fits
	// Exponent is the number of decimals of the business's currency.
	Exponent int
	Location *time.Location
}
