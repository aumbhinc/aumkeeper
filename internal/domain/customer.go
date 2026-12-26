package domain

import "time"

// Customer is someone a workspace's business sells to: a person, a
// company, or a contact person at a company.
type Customer struct {
	ID          int
	WorkspaceID int

	FirstName string
	LastName  string
	Company   string

	Email       string
	PhoneNumber string

	Street  string
	City    string
	State   string
	ZipCode string

	Notes  string
	Status string

	// PriceLevel is retail or wholesale: which prices they pay.
	PriceLevel string

	// WalkIn marks the workspace's "Walk-in customer", used for quick
	// sales to people who don't need a customer record.
	WalkIn bool

	CreatedAt time.Time
	UpdatedAt time.Time

	// OpenedVersion is the UpdatedAt an edit form was opened with. When it
	// is set, a save made since then is kept and this one refused (#1545).
	OpenedVersion time.Time
}

// Customer statuses. Inactive customers stay on record with their orders
// but are no longer offered when placing an order.
const (
	CustomerActive   = "active"
	CustomerInactive = "inactive"
)

// CustomerActivity sums up a customer's orders and invoices.
type CustomerActivity struct {
	Orders     int
	OpenOrders int
	// Sales is the total of orders that were not cancelled, tax included,
	// less what was refunded or voided on them.
	Sales float64
	// Unpaid is what the customer owes on unpaid invoices.
	Unpaid      float64
	UnpaidCount int
	// OldestUnpaid is the earliest-ordered unpaid invoice, the one to
	// collect on first; zero when nothing is owed.
	OldestUnpaidID, OldestUnpaidNumber int
	OldestUnpaidBalance                float64
	LastOrderOn                        *time.Time
	RecentOrders                       []CustomerOrder // newest first
	// RecentMoney is the latest payments, returns and refunds on the
	// customer's account, newest first, signed like a statement line.
	RecentMoney []StatementLine
}

// CustomerOrder is one order in a customer's history.
type CustomerOrder struct {
	ID        int
	Number    int
	OrderDate time.Time
	Status    string
	Total     float64
	// Invoice, if one was issued.
	InvoiceID     int
	InvoiceNumber int
	InvoiceStatus string
	// InvoicePaid is what has been collected on the invoice so far and
	// InvoiceDue what is still owed on it.
	InvoicePaid, InvoiceDue float64
	// Returned is what was refunded or voided on the order, tax included;
	// Voided is set when the whole sale was voided.
	Returned float64
	Voided   bool
}
