package render

// SupplierListView is the list of suppliers (#1731).
type SupplierListView struct {
	TaxForms bool
	Notice   string
	Rows     []SupplierListRow
	// What the list is narrowed and ordered by.
	Search, Kind, Sort string
	Owed, Archived     bool
	Filtered           bool // by search, kind, owed or archived
	Total, Page, Pages int
	Prev, Next         string // addresses of the neighbouring pages, "" at an end
}

// SupplierListRow is one supplier in the list.
type SupplierListRow struct {
	ID                      int64
	Name, Contact, Phone    string
	Kind                    string // "Stock for sale", ...
	OnOrder, Unbilled, Owed string
	OwesSomething           bool
	Archived                bool
}

// SupplierPageView is one supplier's page (#1731).
type SupplierPageView struct {
	Notice, Error string
	Token         string // one-time key for adding a contact

	ID       int64
	Name     string
	Kind     string
	Archived bool
	// Facts are the details that are filled in.
	Facts   []SupplierFact
	Missing string // details not added yet, in words, "" if none
	// Form is the details as the edit form shows them; FormOpen shows it
	// after a save was refused.
	Form     SupplierForm
	FormOpen bool

	OnOrder, Unbilled, Owed string
	OwesSomething           bool

	Contacts   []SupplierContactRow
	NewContact SupplierContactRow // what was typed when adding was refused
	Orders     []PurchaseOrderRow
	MoreOrders bool
	Bills      []SupplierBillRow
	Duplicates []SupplierDuplicateRow
}

// SupplierFact is one filled-in detail. Tel and Mail make the value a link
// to call or write; Web is a web address to link to, or "".
type SupplierFact struct {
	Label, Value, Web string
	Tel, Mail         bool
}

// SupplierForm is the edit form's values.
type SupplierForm struct {
	Name, Kind, Contact, Phone, Email, Address, Website, AccountNumber, Terms, LeadDays, Notes string
}

// SupplierContactRow is one contact.
type SupplierContactRow struct {
	ID                              int64
	Name, Role, Phone, Email, Notes string
	// Open shows the form after it was refused, holding what was typed.
	Open bool
}

// SupplierBillRow is one of a supplier's bills.
type SupplierBillRow struct {
	OrderID      int64
	Order        string // PO-0001
	Invoice      string
	BilledOn     string
	Amount, Owed string
	Open         bool
}

// SupplierDuplicateRow is another supplier that looks like this one.
type SupplierDuplicateRow struct {
	ID   int64
	Name string
	Same string // "name and phone"
}
