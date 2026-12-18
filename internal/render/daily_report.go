package render

// DailyReportView is the owner's daily report (#1100): today's money,
// stock, staff and open work, then the exceptions that need a person.
type DailyReportView struct {
	Unavailable bool
	Label       string // "Friday, Dec 18, 2026"

	SalesToday, SalesYesterday   float64
	OrdersToday, OrdersYesterday int
	Change                       int  // percent against yesterday
	HasChange                    bool // yesterday had sales
	CounterSales, OnlineSales    float64
	Collected                    float64

	GrossProfit       float64
	GrossProfitKnown  bool
	MissingSalesCosts int64
	Expenses          float64
	EstimatedNet      float64
	NetKnown          bool

	InventoryCost     float64
	StockedProducts   int
	ProductsCostUnset int
	OutOfStock        int
	AtReorder         int

	StaffHours string // "12.5"
	ClockedIn  int
	TasksDue   int

	OpenCounterOrders int
	PickupsWaiting    int
	PickupsReady      int
	PendingDecisions  int

	Exceptions []DailyExceptionView
	// HighCount is how many exceptions are marked act today.
	HighCount int
}

// DailyExceptionView is one exception with the page where a person acts.
type DailyExceptionView struct {
	Severity, Kind, Title, Detail, Action, Link string
}
