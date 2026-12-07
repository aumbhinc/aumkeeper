package domain

import "time"

// Ledger entry kinds.
const (
	LedgerIncome  = "income"
	LedgerExpense = "expense"
)

// LedgerEntry is one line of the ledger: a manual entry (ID > 0) or a paid
// invoice (InvoiceID > 0, ID == 0).
type LedgerEntry struct {
	ID          int
	WorkspaceID int
	Date        time.Time // date only
	Kind        string
	Category    string
	Description string
	Amount      float64

	// Set for paid invoices.
	InvoiceID     int
	InvoiceNumber int
}

// FromInvoice reports whether the entry comes from a paid invoice.
func (e LedgerEntry) FromInvoice() bool { return e.InvoiceID > 0 }
