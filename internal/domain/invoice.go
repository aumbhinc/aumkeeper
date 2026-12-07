package domain

import (
	"fmt"
	"time"
)

// Invoice statuses. Unpaid can become paid or void; those are final.
const (
	InvoiceStatusUnpaid = "unpaid"
	InvoiceStatusPaid   = "paid"
	InvoiceStatusVoid   = "void"
)

// Invoice bills a customer for one order.
type Invoice struct {
	ID          int
	WorkspaceID int
	Number      int // per workspace, shown as INV-0001

	OrderID  int
	Order    Order // filled in by List: number, customer, items, notes
	Customer Customer

	IssueDate time.Time // date only
	DueDate   time.Time // date only
	Amount    float64
	Status    string
	PaidOn    time.Time // date only; zero unless paid

	CreatedAt time.Time
	UpdatedAt time.Time
}

// Code is the invoice's display number, e.g. "INV-0007".
func (i Invoice) Code() string { return fmt.Sprintf("INV-%04d", i.Number) }

// Overdue reports whether an unpaid invoice is past its due date on today
// (a date-only value).
func (i Invoice) Overdue(today time.Time) bool {
	return i.Status == InvoiceStatusUnpaid && today.After(i.DueDate)
}
