package domain

import "time"

// Imported order kinds: a draft can be confirmed into an order; a past order
// is only a record.
const (
	ImportedDraft      = "draft"
	ImportedHistorical = "historical"

	// What became of one.
	ImportedKept      = "imported"
	ImportedConfirmed = "confirmed"
	ImportedDiscarded = "discarded"
)

// ImportedOrder is a draft or past order brought in from another system
// (#1756). It is not a sale: it holds no stock, is owed by nobody and is in
// no report. Amounts are in cents.
type ImportedOrder struct {
	ID          int
	WorkspaceID int
	Kind        string
	State       string
	Source      string
	Number      string // as the other system writes it: "#D10"
	NumberKey   string // what makes two numbers the same
	Date        time.Time

	SourceStatus      string // "open", "invoice_sent", "completed" or ""
	InvoiceSent       string
	PaymentStatus     string
	FulfillmentStatus string

	CustomerID    int    // 0 until one is chosen
	Customer      string // the chosen customer's name now (filled in when read)
	Name, Company string // as written in the file
	Email, Phone  string
	Notes         string

	Lines []ImportedLine

	Discount, Shipping, Tax, Total int64
	TaxInclusive                   bool
	Original                       ImportedOriginal

	Version     int
	OrderID     int // the order a confirmed draft became
	OrderNumber int
	CreatedAt   time.Time
	ClosedAt    *time.Time

	// Read with a list instead of Lines.
	LineCount, Units, Unmatched int
}

// ImportedLine is one product line, named as in the file.
type ImportedLine struct {
	ProductID          int    `json:"-"` // 0 until one is chosen
	Product            string `json:"-"` // the chosen product's name now
	Stock              int    `json:"-"`
	NotCounted         bool   `json:"-"` // nobody has said how many there are
	Name, SKU, Barcode string
	Quantity           int
	Unit, Discount     int64
	NotTaxable         bool `json:",omitempty"`
}

// Total is the line's price after its own discount.
func (l ImportedLine) Total() int64 { return l.Unit*int64(l.Quantity) - l.Discount }

// ImportedOriginal is an imported order's date, money and lines as the file
// had them. An amount the file left out is nil.
type ImportedOriginal struct {
	Date                                     string
	Subtotal, Discount, Shipping, Tax, Total *int64
	Lines                                    []ImportedLine
}

// Subtotal is what the lines come to.
func (o ImportedOrder) Subtotal() int64 {
	var c int64
	for _, l := range o.Lines {
		c += l.Total()
	}
	return c
}

// Sum is what the order's parts come to. It differs from Total only for an
// order whose file didn't add up; its Total is then the file's.
func (o ImportedOrder) Sum() int64 {
	s := o.Subtotal() - o.Discount + o.Shipping
	if !o.TaxInclusive {
		s += o.Tax
	}
	return s
}
