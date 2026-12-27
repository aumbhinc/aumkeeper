package domain

import "time"

// Ledger entry kinds.
const (
	LedgerIncome  = "income"
	LedgerExpense = "expense"
)

// LedgerEntry is one line of the ledger: a manual entry (ID > 0), a paid
// invoice (InvoiceID > 0) or a paid pay run (PayrollRunID > 0).
type LedgerEntry struct {
	ID          int
	WorkspaceID int
	Date        time.Time // date only
	Kind        string
	Category    string
	Description string
	Amount      float64
	// RequestKey is the add form's one-time key; "" means none (no repeat
	// check).
	RequestKey string
	// PaidFrom is the account code food was paid from (#1540), or "" for the
	// owner's usual one. It is kept in the journal, not on the entry.
	PaidFrom string
	// InBooks is set on a food purchase just saved: it is in the double-entry
	// books as well (#1540).
	InBooks bool

	// Set for paid invoices.
	InvoiceID     int
	InvoiceNumber int
	// Set for paid pay runs.
	PayrollRunID int
}

// FromInvoice reports whether the entry comes from a paid invoice.
func (e LedgerEntry) FromInvoice() bool { return e.InvoiceID > 0 }

// FromPayroll reports whether the entry comes from a paid pay run.
func (e LedgerEntry) FromPayroll() bool { return e.PayrollRunID > 0 }

// FoodCategory is the Ledger category of food and ingredients bought to cook
// with (#1417). The business summary sets it beside the estimated cost of the
// dishes sold, so its spelling must not change.
const FoodCategory = "Food and ingredients"
