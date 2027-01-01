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

	// ProductsInAll counts the active products when there are more than
	// Products suggests, otherwise 0 (#1395).
	ProductsInAll int

	// FromInvoice is set when Aum filled the form in from an invoice.
	FromInvoice bool
	// FromFile is set when it was filled in from the supplier's file (#1760),
	// and File says how that was read, right after the upload only.
	FromFile bool
	File     *PurchaseBuyFile
	// Counts is what the owner said the file's quantity counts: "file" for
	// what the file says, "cases" or "units".
	Counts string
	// Settled is which of the two the owner's word settled on the lines filled
	// in: "quantity", "cost", "both", or "" when the file said it all.
	Settled string
	// OfferFile shows where to choose such a file: on the empty form, and
	// again when what the quantity counts would bring in more lines.
	OfferFile bool
	// LeftOut are the invoice's lines that are not in the form.
	LeftOut []string
	// Notes say what was changed while filling the form in.
	Notes []string
	Check *PurchaseBuyCheck
}

// PurchaseBuyFile is how a supplier's file was read.
type PurchaseBuyFile struct {
	Lines, Filled int    // in the file, and in the form
	Sum           string // what the lines in the form add up to, "" when there are none
	// Undecided are the lines left out only because the file doesn't say
	// what the quantity counts; AsCases and AsUnits how many of them would be
	// filled in if the owner did.
	Undecided, AsCases, AsUnits int
	Columns                     []PurchaseBuyColumn
	Discounts                   []string // headings whose lines were left out
	NotUsed                     []string // headings
	Sheet                       string
	OtherSheets                 []string // not read
}

// PurchaseBuyColumn is a column of the file, by its heading there.
type PurchaseBuyColumn struct{ Use, Heading string }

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
	// LooksLike are current suppliers whose name is nearly the new one's.
	LooksLike []SupplierDuplicateRow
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

// AllProducts and ListedProducts are ProductsInAll and how many are
// suggested, written with thousands apart.
func (v PurchaseBuyView) AllProducts() string    { return groupThousands(v.ProductsInAll) }
func (v PurchaseBuyView) ListedProducts() string { return groupThousands(len(v.Products)) }
