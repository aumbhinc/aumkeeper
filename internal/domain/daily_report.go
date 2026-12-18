package domain

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Daily owner report (#1100, Operation Aum Operator): one business day on
// one page, so the owner manages by exception. The report only reads and
// recommends. Every action it suggests is a link to the page where a person
// does it (a purchase order, a price, a pickup), never a change made for
// the owner.

// DailyReport is one business day for a workspace.
type DailyReport struct {
	Day       time.Time // business date, date only
	Yesterday time.Time

	// Sales are fulfilled orders less reversals, excluding tax, by
	// business date (the same figures as the executive report).
	SalesToday, SalesYesterday   float64
	OrdersToday, OrdersYesterday int
	CounterSales, OnlineSales    float64 // today, by channel (fulfilled orders only)
	CollectedToday               float64

	GrossProfit       float64
	GrossProfitKnown  bool
	MissingSalesCosts int64

	// Expenses recorded for today: manual ledger expenses plus posted
	// operating and other expense journals (payroll, bills charged to
	// expense). Cost of goods is in gross profit, not here.
	ExpensesToday float64

	// Inventory now, at catalog cost.
	InventoryCost     float64
	StockedProducts   int // active products with stock on hand
	ProductsCostUnset int // of those, how many have no cost
	OutOfStock        int
	AtReorder         int

	// Staff today.
	StaffHours float64
	ClockedIn  int
	TasksDue   int // unfinished and due today or earlier

	// Orders still in progress.
	OpenCounterOrders int
	PickupsWaiting    int // placed online, not yet ready
	PickupsReady      int // ready, not yet collected

	// Owner decisions waiting on the dashboard.
	PendingDecisions int

	Exceptions []OperatingException
}

// Change is today's sales against yesterday's, in percent. ok is false when
// yesterday had no sales to compare with.
func (r DailyReport) Change() (pct int, ok bool) {
	if r.SalesYesterday <= 0 {
		return 0, false
	}
	return int(math.Round((r.SalesToday - r.SalesYesterday) / r.SalesYesterday * 100)), true
}

// EstimatedNet is gross profit less today's recorded expenses. ok is false
// when gross profit is unknown because some sale has no captured cost.
func (r DailyReport) EstimatedNet() (float64, bool) {
	if !r.GrossProfitKnown {
		return 0, false
	}
	return math.Round((r.GrossProfit-r.ExpensesToday)*100) / 100, true
}

// Severity orders exceptions: act today, act this week, worth a look.
const (
	SeverityHigh   = "high"
	SeverityMedium = "medium"
	SeverityLow    = "low"
)

// Exception kinds.
const (
	ExceptionStockout       = "stockout"
	ExceptionLowCover       = "low-cover"
	ExceptionExcess         = "excess"
	ExceptionBelowCost      = "below-cost"
	ExceptionLowMargin      = "low-margin"
	ExceptionPickupWaiting  = "pickup-waiting"
	ExceptionPickupUncalled = "pickup-uncollected"
	ExceptionOpenOrder      = "open-order"
	ExceptionExpenseRising  = "expense-rising"
)

// OperatingException is one thing the owner may want to act on, with the
// page where a person acts.
type OperatingException struct {
	Kind     string
	Severity string
	Title    string // "Bananas"
	Detail   string // "Out of stock · 18 sold in the last 14 days"
	Action   string // "Order more"
	Link     string // "/purchasing"
}

// Thresholds for the operating exceptions. They are deliberately plain so
// an owner can check any line by hand.
const (
	VelocityDays         = 14   // recent sales window for days of cover
	LowCoverDays         = 7    // fewer days of stock than this is a warning
	SlowMoverDays        = 60   // no sale in this many days is slow
	ExcessCoverDays      = 120  // more days of stock than this is excess
	ExcessMinValue       = 25.0 // ignore tied-up stock worth less than this at cost
	LowMarginPercent     = 15.0 // gross margin below this is low
	PickupWaitHours      = 2    // a placed pickup not ready after this long
	PickupUncalledHours  = 24   // a ready pickup not collected after this long
	ExpenseRisePercent   = 25   // an expense this month this much above its average
	ExpenseRiseMinCents  = 5000 // and at least $50 above it
	MaxExceptionsPerKind = 5
)

// ProductSignal is what the report knows about one active product.
type ProductSignal struct {
	ID          int
	Name, SKU   string
	Unit        string
	Stock       int
	Reorder     int
	Price, Cost float64
	// Units sold (fulfilled sales, pack units counted) in the last
	// VelocityDays and SlowMoverDays days, ending today.
	SoldRecent, SoldSlowWindow int
	// Units on open purchase orders not yet received.
	OnOrder int
	// ListedDays is how long the product has been in the catalog, so a
	// new product is not called a slow mover before it could sell.
	ListedDays int
}

// PickupSignal is one online order still in progress.
type PickupSignal struct {
	Number int
	Stage  string    // new, preparing, ready
	Since  time.Time // placed (new, preparing) or ready (ready)
}

// OpenOrderSignal is a counter order placed before today and still open.
type OpenOrderSignal struct {
	Number int
	Date   time.Time
}

// ExpenseSignal is one expense line's month to date against its average
// over earlier months.
type ExpenseSignal struct {
	Name                      string
	MonthCents, PriorAvgCents int64
}

// OperatingSignals is the input to OperatingExceptions.
type OperatingSignals struct {
	Now        time.Time
	Products   []ProductSignal
	Pickups    []PickupSignal
	OpenOrders []OpenOrderSignal
	Expenses   []ExpenseSignal
}

// OperatingExceptions turns the day's signals into exceptions, most severe
// first, at most MaxExceptionsPerKind of each kind. It is a pure function
// so every rule can be checked by hand.
func OperatingExceptions(s OperatingSignals) []OperatingException {
	byKind := map[string][]rankedException{}
	add := func(rank float64, e OperatingException) {
		byKind[e.Kind] = append(byKind[e.Kind], rankedException{rank, e})
	}

	for _, p := range s.Products {
		name := p.Name
		perDay := float64(p.SoldRecent) / VelocityDays
		switch {
		case p.Stock <= 0 && p.SoldRecent > 0:
			add(float64(p.SoldRecent), OperatingException{Kind: ExceptionStockout, Severity: SeverityHigh, Title: name,
				Detail: fmt.Sprintf("Out of stock · %d sold in the last %d days%s", p.SoldRecent, VelocityDays, onOrder(p.OnOrder)),
				Action: "Order more", Link: "/purchasing"})
		case p.Stock > 0 && perDay > 0 && float64(p.Stock+p.OnOrder)/perDay < LowCoverDays:
			days := float64(p.Stock) / perDay
			add(-days, OperatingException{Kind: ExceptionLowCover, Severity: SeverityMedium, Title: name,
				Detail: fmt.Sprintf("%d %s left · about %s at recent sales%s", p.Stock, p.Unit, daysText(days), onOrder(p.OnOrder)),
				Action: "Order more", Link: "/purchasing"})
		}

		value := float64(p.Stock) * p.Cost
		if p.Stock > 0 && value >= ExcessMinValue {
			switch {
			case p.SoldSlowWindow == 0 && p.ListedDays >= SlowMoverDays:
				add(value, OperatingException{Kind: ExceptionExcess, Severity: SeverityLow, Title: name,
					Detail: fmt.Sprintf("No sale in %d days · %d %s on hand, %s at cost", SlowMoverDays, p.Stock, p.Unit, money(value)),
					Action: "Review", Link: fmt.Sprintf("/products/%d", p.ID)})
			case perDay > 0 && float64(p.Stock)/perDay > ExcessCoverDays:
				add(value, OperatingException{Kind: ExceptionExcess, Severity: SeverityLow, Title: name,
					Detail: fmt.Sprintf("About %s of stock · %s at cost", daysText(float64(p.Stock)/perDay), money(value)),
					Action: "Review", Link: fmt.Sprintf("/products/%d", p.ID)})
			}
		}

		if p.Price > 0 && p.Cost > 0 {
			margin := (p.Price - p.Cost) / p.Price * 100
			switch {
			case p.Cost >= p.Price:
				add(p.Cost-p.Price, OperatingException{Kind: ExceptionBelowCost, Severity: SeverityHigh, Title: name,
					Detail: fmt.Sprintf("Sells for %s and costs %s", money(p.Price), money(p.Cost)),
					Action: "Check price", Link: fmt.Sprintf("/products/%d", p.ID)})
			case margin < LowMarginPercent && (p.SoldRecent > 0 || p.Stock > 0):
				add(float64(p.SoldRecent)+1-margin/100, OperatingException{Kind: ExceptionLowMargin, Severity: SeverityLow, Title: name,
					Detail: fmt.Sprintf("%.0f%% margin · sells for %s, costs %s", math.Floor(margin), money(p.Price), money(p.Cost)),
					Action: "Check price", Link: fmt.Sprintf("/products/%d", p.ID)})
			}
		}
	}

	for _, p := range s.Pickups {
		hours := s.Now.Sub(p.Since).Hours()
		switch {
		case (p.Stage == "new" || p.Stage == "accepted" || p.Stage == "preparing") && hours >= PickupWaitHours:
			add(hours, OperatingException{Kind: ExceptionPickupWaiting, Severity: SeverityHigh, Title: fmt.Sprintf("Pickup ORD-%04d", p.Number),
				Detail: fmt.Sprintf("Placed %s ago and not ready", hoursText(hours)), Action: "Open queue", Link: "/orders/pickups"})
		case p.Stage == "ready" && hours >= PickupUncalledHours:
			add(hours, OperatingException{Kind: ExceptionPickupUncalled, Severity: SeverityMedium, Title: fmt.Sprintf("Pickup ORD-%04d", p.Number),
				Detail: fmt.Sprintf("Ready %s ago and not collected", hoursText(hours)), Action: "Open queue", Link: "/orders/pickups"})
		}
	}

	for _, o := range s.OpenOrders {
		days := int(s.Now.Sub(o.Date).Hours() / 24)
		add(float64(days), OperatingException{Kind: ExceptionOpenOrder, Severity: SeverityMedium, Title: fmt.Sprintf("Order ORD-%04d", o.Number),
			Detail: fmt.Sprintf("Open since %s", o.Date.Format("Jan 2")), Action: "Open order", Link: "/orders"})
	}

	for _, e := range s.Expenses {
		if e.PriorAvgCents <= 0 {
			continue
		}
		rise := e.MonthCents - e.PriorAvgCents
		if rise < ExpenseRiseMinCents || rise*100/e.PriorAvgCents < ExpenseRisePercent {
			continue
		}
		add(float64(rise), OperatingException{Kind: ExceptionExpenseRising, Severity: SeverityLow, Title: e.Name,
			Detail: fmt.Sprintf("%s this month · usual month %s", money(Dollars(e.MonthCents)), money(Dollars(e.PriorAvgCents))),
			Action: "Review books", Link: "/ledger"})
	}

	var out []OperatingException
	for _, list := range byKind {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].rank != list[j].rank {
				return list[i].rank > list[j].rank
			}
			return list[i].Title < list[j].Title
		})
		if len(list) > MaxExceptionsPerKind {
			list = list[:MaxExceptionsPerKind]
		}
		for _, r := range list {
			out = append(out, r.OperatingException)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := severityRank(out[i].Severity), severityRank(out[j].Severity); a != b {
			return a < b
		}
		if a, b := kindRank(out[i].Kind), kindRank(out[j].Kind); a != b {
			return a < b
		}
		return false
	})
	return out
}

type rankedException struct {
	rank float64
	OperatingException
}

var kindOrder = []string{ExceptionStockout, ExceptionPickupWaiting, ExceptionBelowCost, ExceptionLowCover,
	ExceptionPickupUncalled, ExceptionOpenOrder, ExceptionLowMargin, ExceptionExcess, ExceptionExpenseRising}

func kindRank(k string) int {
	for i, x := range kindOrder {
		if x == k {
			return i
		}
	}
	return len(kindOrder)
}

func severityRank(s string) int {
	switch s {
	case SeverityHigh:
		return 0
	case SeverityMedium:
		return 1
	}
	return 2
}

func onOrder(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" · %d on order", n)
}

func daysText(d float64) string {
	n := int(math.Floor(d))
	if n < 1 {
		return "less than a day"
	}
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

func hoursText(h float64) string {
	n := int(math.Floor(h))
	if n >= 48 {
		return fmt.Sprintf("%d days", n/24)
	}
	if n == 1 {
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", n)
}

func money(v float64) string {
	neg := v < 0
	c := int64(math.Round(math.Abs(v) * 100))
	whole, frac := c/100, c%100
	s := fmt.Sprintf("%d", whole)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		return fmt.Sprintf("-$%s.%02d", s, frac)
	}
	return fmt.Sprintf("$%s.%02d", s, frac)
}
