package domain

import "time"

// PeriodRecords is what a business recorded about checks and repairs
// in a period (#1428).
type PeriodRecords struct {
	Required, OnTime, Missed int // checks a rule or safety asks for
	Repairs, RepairsDone     int // asked for on a round
	ClockDays                int // days somebody clocked in
}

// ResultPeriod is one side of a before-and-after comparison.
type ResultPeriod struct {
	From, To         time.Time // inclusive business dates
	Days             int
	SalesDays        int // days with sales
	Sales            float64
	GrossProfit      float64
	GrossProfitKnown bool
	WasteCents       int64
	WasteLines       int
	WasteUnknown     int // lines with no cost
	StaffHours       float64
	PeriodRecords
}

// PerDay spreads an amount over the period.
func (p ResultPeriod) PerDay(v float64) float64 {
	if p.Days == 0 {
		return 0
	}
	return v / float64(p.Days)
}

// BooksMonth is a calendar month in the books. Its figures mean something
// only when it holds both sales and bills.
type BooksMonth struct {
	Month                   time.Time // its first day
	ProfitCents, BillsCents int64     // bills: operating and other expenses
	HasSales, HasBills      bool
}

// Complete reports whether the month can be shown.
func (m BooksMonth) Complete() bool { return m.HasSales && m.HasBills }

// WeekProblems is what a week left unsolved. It names no person.
type WeekProblems struct {
	Repairs     []OpenRepair // asked for on a round and not finished, oldest first
	RepairCount int
	Missed      []TitleCount // checks a rule or safety asks for
	OutOfRange  []TitleCount // readings outside a limit
}

// OpenRepair is a repair nobody has finished.
type OpenRepair struct {
	Title string
	Since time.Time
}

// TitleCount is how often something happened to one routine.
type TitleCount struct {
	Title string
	Count int
}

// LaborCost is what the clocked hours of a period cost before overtime and
// payroll taxes. Known is false when someone who worked has no hourly wage.
type LaborCost struct {
	Cents int64
	Known bool
}
