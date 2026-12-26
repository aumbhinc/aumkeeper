package render

// PayablesView is what is owed to suppliers (#1732): the bills still open
// on a date by supplier and age, with the forms that record a payment or a
// credit, or, when Statement is set, one supplier's statement.
type PayablesView struct {
	Notice, Error string
	AsOf          string // 2026-12-25, the date field's value
	AsOfLabel     string // "Dec 25, 2026"
	Today         string // the latest date that can be asked for
	Past          bool   // AsOf is before today, so nothing can be recorded here
	Total         string
	Buckets       []PayablesBucket
	Suppliers     []PayablesSupplier
	// The page's total against accounts payable in the books on the same
	// date. Difference is without its sign: BooksMore says which is larger.
	Books, Difference string
	Differs           bool
	BooksMore         bool
	PayAccounts       []PayAccountOption
	CreditReasons     []CreditReason
	Statement         *SupplierStatementView
}

// PayablesBucket is what is owed on bills of one age.
type PayablesBucket struct {
	Label  string // "31 to 60 days"
	Amount string
	Any    bool
}

// PayablesSupplier is one supplier's open bills. ID is 0 for the bills with
// no supplier on record, which can't be paid here.
type PayablesSupplier struct {
	ID       int64
	Name     string
	Archived bool
	Total    string
	Buckets  []PayablesBucket
	Bills    []PayablesBill
	Token    string // the payment form's one-time key
	Account  int64  // the account chosen before an error
}

// PayablesBill is one open bill. The entered values are what was typed
// before an error, so nothing has to be typed again.
type PayablesBill struct {
	ID, POID int64
	Label    string // "Invoice INV-7", "Bill", or what the books say
	Order    string // PO-0001
	Date     string
	Age      string // "45 days old"
	Old      bool   // over 30 days
	Billed   string
	Settled  string // paid and credited so far, "" if nothing
	Owed     string
	Amount   string // on the payment form: what is owed, or what was typed
	Ticked   bool
	TaxHeld  string // tax claimed back on it, "" if none: a credit asks for its tax
	Credit   CreditForm
}

// CreditForm is a bill's "Record a credit" form.
type CreditForm struct {
	Open                      bool
	Token                     string
	Amount, Tax, Number, Note string
	Reason                    string
}

// CreditReason is why a supplier gives a credit.
type CreditReason struct{ Code, Label string }

// SupplierStatementView is one supplier's statement.
type SupplierStatementView struct {
	SupplierID         int64
	Supplier           string
	Archived           bool
	From, To           string // field values
	FromLabel, ToLabel string
	Opening, Closing   string
	Billed, Paid       string
	Credited           string
	Reversed           string // "" when no payment was reversed
	Lines              []SupplierStatementLine
}

// SupplierStatementLine is one dated change: Added raises what is owed,
// Taken lowers it.
type SupplierStatementLine struct {
	Date, What, Detail    string
	Added, Taken, Balance string
}
