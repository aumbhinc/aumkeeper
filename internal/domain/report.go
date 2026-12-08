package domain

import "time"

// ExecutiveSummary is the executive report for a workspace and a date
// range (From and To inclusive, date-only values).
type ExecutiveSummary struct {
	From, To time.Time

	// Sales: orders dated in the range that are not cancelled, before sales
	// tax (the tax collected is owed to the state, not earned).
	Orders     int
	Sales      float64
	DailySales []DailyAmount // one per day in the range

	// Invoices issued in the range (not void) and payments received in it.
	Invoiced  float64
	Collected float64

	// As of today, regardless of range.
	Outstanding  float64
	Overdue      float64
	OverdueCount int

	TopProducts  []RankedAmount // by sales in the range
	TopCustomers []RankedAmount
	LowStock     []Product

	// Staff hours worked in the range (open shifts count up to now).
	StaffHours  float64
	ActiveStaff int
}

// DailyAmount is one day's total.
type DailyAmount struct {
	Day    time.Time
	Amount float64
}

// RankedAmount is a name with a total (and a quantity for products).
type RankedAmount struct {
	Name     string
	Quantity int
	Amount   float64
}
