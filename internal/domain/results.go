package domain

import "time"

// PeriodRecords is what a business recorded about checks and repairs
// in a period (#1428).
type PeriodRecords struct {
	Required, OnTime, Missed int        // checks a rule or safety asks for
	Repairs, RepairsDone     int        // asked for on a round
	ClockDays                int        // days somebody clocked in
	LongShifts               int        // over 16 hours: somebody forgot to clock out
	WasteDays                int        // days with waste on record
	Rounds                   int        // every round, of routines since removed too
	FirstSale                *time.Time // the business's first sale ever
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
