package render

// ImportedOrdersView is the page of drafts and past orders brought in from
// Shopify (/draft-orders): the list, or the check of a file.
type ImportedOrdersView struct {
	Kind    string // "draft" or "historical"
	Past    bool   // Kind is "historical"
	Problem string
	Notice  string
	Rows    []ImportedOrderRow
	// Older and Newer are the pages of the list beside this one, 0 for none.
	Older, Newer int

	// The check of a file.
	Checking       bool
	Add, Skip, Fix int
	Lines          int
	List           string // the file's orders, to send back
	Check          []ImportedCheckRow
	Customers      []ImportedMissing
	Products       []ImportedMissing
	NewCustomers   int
	NewProducts    int
	AllProducts    string // "later" or "new"
	Ignored        []string
	Removed        bool
	LeftOut        string // orders that could not be read, to send back

	// Order is one imported order (/draft-orders/{id}).
	Order ImportedOrderDetail
}

// ImportedOrderRow is one imported order in the list.
type ImportedOrderRow struct {
	ID        int
	Number    string
	Customer  string
	Date      string
	Items     string // "54 products, 269 items"
	Total     string
	Status    string // "Invoice sent"
	Todo      string // what is still to choose
	OrderCode string // the order it became, "ORD-0042"
	OrderID   int
}

// ImportedCheckRow is one order on the check page.
type ImportedCheckRow struct {
	Line       int
	Number     string
	Label      string // "Will import", "Skipped", "Needs a fix"
	Customer   string
	CustomerBy string // how the customer was found
	Date       string
	Items      string
	Matched    string // "50 of 54 products found"
	Status     string
	Total      string
	Reasons    []string
	Notes      []string
	ExistingID int
	Products   []ImportedCheckLine
}

// ImportedCheckLine is one product line on the check page.
type ImportedCheckLine struct{ Name, Detail, Match string }

// ImportedMissing is a customer or product to decide about.
type ImportedMissing struct {
	Key     string
	Label   string
	Detail  string
	Pick    string
	Typed   string
	Problem string
	Like    []ImportedOption
}

// ImportedOption is one record to choose.
type ImportedOption struct{ Value, Label string }

// ImportedOrderDetail is one imported order, to review, edit and confirm.
type ImportedOrderDetail struct {
	ID, Version int
	Number      string
	State       string
	Open        bool // it can still be changed
	Status      string
	InvoiceSent string
	Customer    string // the chosen customer
	FileName    string // the customer as the file names them
	Contact     string
	Date        string // 2026-10-29
	DateLabel   string
	Notes       string
	Items       string
	Discount    string
	Shipping    string
	Tax         string
	TaxNote     string
	Subtotal    string
	Total       string
	Imported    string // the total as imported, when it differs now
	Lines       []ImportedDetailLine
	Todo        []string
	Uncounted   string // what confirming does for products nobody counted
	Today       string
	OrderID     int
	OrderCode   string
	Closed      string // when it was confirmed or discarded
	Edited      ImportedEdited
}

// ImportedDetailLine is one line of the edit form.
type ImportedDetailLine struct {
	Index    int // -1 for a line to add
	Name     string
	SKU      string
	Product  string // the chosen product
	Typed    string // what was typed to choose another
	Quantity string
	Price    string
	Discount string
	Total    string
	Problem  string
}

// ImportedEdited is what was typed when an edit could not be saved.
type ImportedEdited struct {
	Customer    string
	AddCustomer bool
	Problems    map[string]string // by field
}
