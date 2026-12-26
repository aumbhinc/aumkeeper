package render

// PurchaseBuyView is the page that records a delivery and its invoice in one
// step (#1733): the form when Check is nil, otherwise the check screen.
type PurchaseBuyView struct {
	Error string
	Token string // one-time key, kept from the form through the check screen

	Suppliers    []SupplierRow // ID and Name only
	SupplierID   int64
	SupplierName string // a new supplier's name, as typed
	Products     []string
	Lines        []PurchaseBuyLine
	Invoice      string
	Total        string
	Tax          string
	TaxForm      *BillTaxForm // nil while the business hasn't said how tax on purchases is treated
	Ahead        bool
	AheadReason  string
	Pay          string // "", "owed" or a pay account's id
	PayAccounts  []PayAccountOption

	// FromInvoice is set when Aum filled the form in from an invoice.
	FromInvoice bool
	// LeftOut are the invoice's lines that are not in the form.
	LeftOut []string
	// Notes say what was changed while filling the form in.
	Notes []string
	Check *PurchaseBuyCheck
}

// PurchaseBuyLine is one row of the form, as typed.
type PurchaseBuyLine struct {
	// ProductID is the product Item was filled in from, 0 when it was typed.
	// It counts only while Item still names that product.
	ProductID         int
	Item, Units, Cost string
	CaseUnits         string // units in a case; then Units are cases and Cost is one case's
}

// PurchaseBuyCheck is what confirming will record.
type PurchaseBuyCheck struct {
	Supplier    string
	NewSupplier bool
	// Order is the order this form already made, "" on a first try.
	// OrderReceived says all of its products are in stock, OrderPartReceived
	// that some are (a delivery received by hand on the order's own page);
	// with neither, nothing was received on it.
	Order             string
	OrderID           int64
	OrderReceived     bool
	OrderPartReceived bool
	Lines             []PurchaseBuyCheckLine
	// Sum is what the lines cost; Bill the bill's total and Tax its tax.
	Sum, Bill, Tax string
	// Over is how much the bill is above the lines, and Under how much below.
	Over, Under string
	PaidFrom    string // "" when it is owed
	Today       string // the date the bill and payment get
	// UsedOn is the other order this invoice number is already on, "" if
	// none; then nothing can be confirmed. UsedUnbilled says that order was
	// received with the number but never billed.
	UsedOn       string
	UsedOnID     int64
	UsedUnbilled bool
}

// PurchaseBuyCheckLine is one line on the check screen.
type PurchaseBuyCheckLine struct {
	ProductID         int
	Name, SKU         string
	Units             int    // cases when CaseOf is set
	CostValue         string // "2.50", sent back with the form
	Cost, Total       string // of one unit or, when CaseOf is set, one case
	CaseOf            int    // units in a case; 0 on a line of single units
	Cases             string // "2 cases of 12 (24 units)"
	UnitCost          string // of one unit: "$2.0833" when it isn't whole cents
	StockBefore       int
	StockAfter        int
	NotCounted        bool
	OldCost           string // "" when the cost is unchanged
	NoCost            bool   // the product had no cost
	Price             string // "" when the product has none
	OldMargin, Margin string // "40%", "" when it can't be stated
	MarginDrop        bool
}
