package domain

import "time"

// ExecutiveSummary is the executive report for a workspace and a date
// range (From and To inclusive, date-only values).
type ExecutiveSummary struct {
	From, To time.Time

	// Sales are fulfilled orders less reversals, excluding sales tax.
	Orders             int
	Sales              float64
	DailySales         []DailyAmount // one per day in the range
	SalesTax           float64
	GrossProfit        float64
	GrossProfitKnown   bool
	FoodBought         float64 // Ledger expenses under FoodCategory
	Food               FoodCosts
	EstimatedFoodCost  float64 // in GrossProfit, but not in the books (#1158)
	UncountedCost      float64 // in GrossProfit: ingredients used beyond the stock count (#1529)
	MissingSalesCosts  int64
	MissingReturnCosts int64
	// MissingCostProducts names the products behind MissingSalesCosts, most
	// sale lines first, at most MissingCostLimit of them (#1294).
	MissingCostProducts []MissingCostProduct
	MissingCostMore     bool // more products than listed

	// Invoices issued in the range (not void) and net payments received in it.
	Invoiced  float64
	Collected float64

	// As of today, regardless of range.
	Outstanding  float64
	Overdue      float64
	OverdueCount int

	TopProducts  []RankedAmount // by sales in the range
	TopCustomers []RankedAmount
	LowStock     []Product
	NotCounted   int // active products nobody has counted yet, not in LowStock

	// Staff hours worked in the range (open shifts count up to now).
	StaffHours  float64
	ActiveStaff int
}

// MissingCostLimit caps how many products the executive report names as
// missing a cost.
const MissingCostLimit = 10

// MissingCostProduct is a product whose fulfilled sale lines in a range
// have no recorded cost, so gross profit can't be given (#1294). Costs are
// captured on each line when the sale is made and never filled in later, so
// adding a cost now counts toward new sales only.
type MissingCostProduct struct {
	ProductID int    // 0 for lines not tied to a catalog product
	Name      string // the catalog name; empty when ProductID is 0
	Lines     int64  // sale lines in the range without a cost
	CostNow   bool   // the product has a cost on file today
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
