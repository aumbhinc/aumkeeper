package domain

import "time"

// Compliance check severities, most urgent first.
const (
	SeverityHigh   = "high"
	SeverityMedium = "medium"
	SeverityLow    = "low"
)

// ComplianceCheck is one item on the compliance checklist. Count 0 means
// the check passes.
type ComplianceCheck struct {
	Key      string
	Area     string // Staff, Payroll, Sales, Inventory
	Severity string
	Title    string
	Fix      string // what to do
	Link     string // where to do it
	Count    int
	Examples []string // up to five affected names
}

// ComplianceData is the raw data behind the checks.
type ComplianceData struct {
	// Active staff missing each item (names).
	MissingSSN, MissingAddress, MissingPhone, MissingPay []string
	// Monday dates of recent ended weeks with hours but no pay run.
	UnpaidWeeks []time.Time
	// Unpaid invoices past due (codes with customer).
	OverdueInvoices []string
	// Open orders older than the threshold (codes with customer).
	StaleOrders []string
	// Active products at or below reorder level (names).
	LowStock []string
}
