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
