package domain

import (
	"fmt"
	"math"
	"time"

	"aumkeeper/internal/currency"
)

// Invoice statuses. An unpaid invoice becomes paid once its payments add
// up to its amount (it is "partly paid" until then), or void if nothing
// has been paid. Paid becomes unpaid again only if a payment is removed.
const (
	InvoiceStatusUnpaid = "unpaid"
	InvoiceStatusPaid   = "paid"
	InvoiceStatusVoid   = "void"
)

// Invoice bills a customer for one order.
type Invoice struct {
	ID          int
	WorkspaceID int
	Number      int    // per workspace, shown as INV-0001
	Currency    string // the business's ISO code; filled in by List
	// Tax is the tax's name and the seller's registration number, to print.
	Tax currency.Tax

	OrderID  int
	Order    Order // filled in by List: number, customer, items, notes
	Customer Customer

	IssueDate time.Time // date only
	DueDate   time.Time // date only
	Amount    float64
	Status    string
	PaidOn    time.Time // date only; zero unless paid (the last payment's day)

	// AmountPaid is the sum of Payments.
	AmountPaid float64
	// Payments received so far, oldest first (filled in by List).
	Payments []InvoicePayment

	CreatedAt time.Time
	UpdatedAt time.Time
}

// Balance is what is still owed: zero for paid and void invoices.
func (i Invoice) Balance() float64 {
	if i.Status != InvoiceStatusUnpaid {
		return 0
	}
	return math.Max(0, math.Round((i.Amount-i.AmountPaid)*100)/100)
}

// PartlyPaid reports whether some, but not all, of an unpaid invoice has
// been paid.
func (i Invoice) PartlyPaid() bool {
	return i.Status == InvoiceStatusUnpaid && i.AmountPaid > 0
}

// Code is the invoice's display number, e.g. "INV-0007".
func (i Invoice) Code() string { return fmt.Sprintf("INV-%04d", i.Number) }

// Overdue reports whether an unpaid invoice is past its due date on today
// (a date-only value).
func (i Invoice) Overdue(today time.Time) bool {
	return i.Status == InvoiceStatusUnpaid && today.After(i.DueDate)
}

// InvoicePayment is money received against an invoice.
type InvoicePayment struct {
	ID        int
	InvoiceID int
	PaidOn    time.Time // date only
	Amount    float64
	Method    string // a PaymentMethods key
	// Reference is a check number, card's last four digits, transaction
	// ID or similar.
	Reference  string
	Note       string
	RecordedBy string // email of who recorded it
	// RequestKey is the form's one-time key; "" means none (no repeat check).
	RequestKey string
	CreatedAt  time.Time
}

// PaymentMethod is a way customers pay.
type PaymentMethod struct {
	Key   string
	Label string
	// RefLabel names what goes in the reference field ("" for none).
	RefLabel string
}

// Payment method keys.
const (
	PayCash         = "cash"
	PayCard         = "card"
	PayCheck        = "check"
	PayBankTransfer = "bank_transfer"
	PayZelle        = "zelle"
	PayVenmo        = "venmo"
	PayCashApp      = "cashapp"
	PayPayPal       = "paypal"
	PayOther        = "other"
)

// PaymentMethods lists how payments can be recorded, most common first.
var PaymentMethods = []PaymentMethod{
	{PayCash, "Cash", ""},
	{PayCard, "Card", "Last 4 digits or receipt number"},
	{PayCheck, "Check", "Check number"},
	{PayBankTransfer, "Bank transfer (ACH or wire)", "Transfer reference"},
	{PayZelle, "Zelle", "Confirmation number"},
	{PayVenmo, "Venmo", "Transaction ID"},
	{PayCashApp, "Cash App", "Transaction ID"},
	{PayPayPal, "PayPal", "Transaction ID"},
	{PayOther, "Other", "Reference"},
}

// PaymentMethodLabel names a payment method ("Card"), or returns key.
func PaymentMethodLabel(key string) string {
	for _, m := range PaymentMethods {
		if m.Key == key {
			return m.Label
		}
	}
	return key
}
