// Package advice turns a business's own records into recommendations an
// owner can check (#1467).
//
// It is arithmetic, not a model: the repository reads Facts, and each rule
// here compares them and either says nothing or returns one Item with its
// reason, the records behind it, what it could be worth and its limits.
// Nothing in this package reads a database, calls an AI model or changes
// anything. AI recommends, the owner approves; here not even the
// recommendation is a model's.
//
// Two rules hold everywhere:
//
//   - A figure that the records can't support is left out, never guessed. A
//     missing cost is unknown, not zero.
//   - A benefit is an estimate. Its Basis says how it was worked out, and
//     its Limits say what could make it wrong.
package advice

import (
	"sort"
	"time"
)

// WindowDays is the length of the recent and the earlier period compared:
// four whole weeks, so both hold the same weekdays.
const WindowDays = 28

// PriceDays is how old a supplier's last price may be and still count.
const PriceDays = 180

// Groups an Item belongs to, in the order the page shows them.
const (
	GroupProfit = "profit"
	GroupBuying = "buying"
	GroupStock  = "stock"
	GroupMoney  = "money"
)

// Urgency orders items before money does.
type Urgency int

const (
	Now  Urgency = 1 // losing money or sales today
	Soon Urgency = 2 // this week
	Plan Urgency = 3 // when there is time
)

// Figure is one record behind an item.
type Figure struct{ Label, Value string }

// Item is one recommendation.
type Item struct {
	// Kind names the rule; Ref the record it is about (a product, supplier,
	// order or account id; 0 for the whole business). Together they name
	// the same question from one day to the next.
	Kind string
	Ref  int
	// Period is set when the question is about one month, "2026-11": next
	// month's is another question.
	Period  string
	Group   string
	Urgency Urgency
	Title   string // what was found
	Do      string // what the owner can do
	Why     string // the reasoning, with its figures
	Figures []Figure
	// Benefit is the estimate in words; empty when the records support
	// none. BenefitCents orders items and is 0 when there is no estimate.
	Benefit      string
	BenefitCents int64
	// Size counts what is wrong when there is no estimate: units returned,
	// days late. A much larger one is asked about again early.
	Size int64
	// Since is when goods last arrived, for a question about running out.
	// A new shortage after a delivery is a new question.
	Since     time.Time
	Basis     string // how the estimate was worked out
	Limits    string // what it can't know
	URL, Link string
}

// Sales are one product's figures over one period, net of returns.
type Sales struct {
	Units         int64 // single stock units
	ReturnedUnits int64
	NetCents      int64 // after discounts and refunds, without tax
	CostCents     int64 // from the cost captured at each sale
	CostKnown     bool  // every line had a captured cost
	// SoldUnits are the period's sales alone, before any return.
	SoldUnits int64
	// OwnReturnedUnits came back from the period's own sales. Only these
	// come off the pace: a return of an older sale says nothing about how
	// fast it sells now.
	OwnReturnedUnits int64
	// OpenUnits are on orders placed in the period and not handed over yet.
	// They have left the stock count already.
	OpenUnits int64
	// Kept are the sales that stand: units refunded with the goods back on
	// the shelf were undone, so they say nothing about price or cost. What a
	// unit sold for and cost comes from these. A damaged return gives the
	// money back but not the goods, so after returns neither figure is a
	// unit's, and those units stay.
	KeptUnits, KeptNetCents, KeptCostCents int64
}

// Purchase is one recorded delivery's unit cost.
type Purchase struct {
	SupplierID int // 0 when the delivery named none
	Supplier   string
	UnitCents  float64 // cents a unit, up to 4 decimals of a dollar
	On         time.Time
	// PackUnits is how many units came in a case, 1 for single units, and
	// PackCents what the case cost. Only the buying plan's facts have them.
	PackUnits int
	PackCents int64
}

// Product is what the records say about one active product.
type Product struct {
	ID   int
	Name string
	// Goods is set when the stock count means things on a shelf. A dish
	// made to order or an hour of work also has a stock number, but it
	// says nothing about buying, waste or money tied up.
	Goods bool
	// NotCounted is set when Stock is 0 only because nobody has counted it
	// (#1650): it is unknown, not an empty shelf.
	NotCounted         bool
	PriceCents         int64
	CostCents          int64 // 0: no cost on file
	Stock              int64
	ReorderLevel       int64
	DaysOnFile         int // since it was added
	Recent, Prior      Sales
	LastSold           time.Time // or ordered; zero: never
	LastReceived       time.Time // zero: never
	ArrivedAt          time.Time // the same delivery, to the second
	OnOrder            int64     // sent or partly received, still to come
	Unsent             int64     // in draft or approved orders the supplier hasn't been sent
	LeadDays           int       // the last supplier's, 0 when not on file
	CountedShort       int64
	CountedShortEvents int
	CountedMore        int64 // found over the records in the same time
	// Purchases are deliveries with a cost, newest first.
	Purchases []Purchase
}

// Period is the whole business over one period.
type Period struct {
	NetCents, CostCents int64
	CostKnown           bool
	Orders              int64
	DiscountCents       int64 // discounts given, before refunds
	ListCents           int64 // what the same sales came to before discounts
	DaysWithSales       int
}

// Gross is gross profit, false when any cost is missing.
func (p Period) Gross() (int64, bool) { return p.NetCents - p.CostCents, p.CostKnown }

// Hour is one hour of the day over the recent period.
type Hour struct {
	Hour         int
	Orders       int64
	NetCents     int64
	CostCents    int64
	CostKnown    bool
	StaffMinutes int64
	Days         int // days on which somebody was clocked in or something sold
}

// Account is one expense account's activity in the last full month.
type Account struct {
	ID              int
	Name            string
	Cents, AvgCents int64 // the month, and the average of those before
	Months          int   // months before with anything posted; AvgCents is over these
}

// Books are the posted journals' figures for the last full month.
type Books struct {
	Month          time.Time
	OperatingCents int64 // operating and other expenses
	Accounts       []Account
	SalesCents     int64 // recorded net sales in the same month
	GrossCents     int64
	GrossKnown     bool
	DaysWithSales  int
	SoldBefore     bool // at least 5 days with sales in the 4 weeks before the month
}

// Debtor is one customer with overdue invoices.
type Debtor struct {
	ID           int
	Name         string
	Invoices     int
	OverdueCents int64
	OldestDays   int
}

// Order is an open purchase order past its expected date.
type Order struct {
	ID, Number int
	Supplier   string
	DaysLate   int
	Units      int64
	CostCents  int64
}

// Waste is stock recorded as damaged, expired or lost in the recent period.
type Waste struct {
	ProductID int
	Name      string
	Units     int64
	CostCents int64
	CostKnown bool
}

// Facts is everything the rules read about one business.
type Facts struct {
	Today         time.Time // the business's own date
	From, To      time.Time // the recent period, whole days, To is yesterday
	Products      []Product
	Recent, Prior Period
	Hours         []Hour
	Books         *Books // nil when nothing is posted or they can't be read
	Debtors       []Debtor
	LateOrders    []Order
	Waste         []Waste
	// NotCounted is how many active products nobody has counted yet.
	NotCounted int
	// Cut is set when there were more products than are read, so the ones
	// that sold least are missing. Only the buying plan's facts say.
	Cut bool
	// Money formats cents in the business's own currency.
	Money func(cents int64) string
	// Scale makes the smallest amounts worth showing fit the currency (see
	// Scale). 0 means 1.
	Scale int64
	// ActiveStaff is how many people work there.
	ActiveStaff int
	// Forecast is the check of the sales pace against what then happened.
	Forecast Forecast
}

// Scale is how many units of a currency make about as small an amount as
// one dollar does in a shop. It is a judgement for thresholds only: it is
// not an exchange rate and nothing is ever converted with it.
func Scale(code string) int64 {
	if code == "NPR" {
		return 100
	}
	return 1
}

// small is a threshold written in cents of a dollar, in the business's own
// currency.
func (f *Facts) small(cents int64) int64 { return cents * max(f.Scale, 1) }

// Rules, in no special order; Recommend sorts what they return.
var productRules = []func(*Facts, *Product) *Item{
	soldBelowCost, pricedBelowCost, thinMargin, missingCost, costRose, salesFell, manyReturns,
	soldOut, reorder, tooMuchStock, notSelling, overOrdered, cheaperSupplier, countedShort,
}

var businessRules = []func(*Facts) []Item{
	marginFell, discountsGrew, breakEven, expensesRose, quietHours, wasted, overdue, lateOrders,
}

// Recommend runs every rule and returns the items, most urgent first, then
// by estimated value, then by name so that the order never flickers.
func Recommend(f *Facts) []Item {
	var out []Item
	for i := range f.Products {
		for _, rule := range productRules {
			if it := rule(f, &f.Products[i]); it != nil {
				out = append(out, *it)
			}
		}
	}
	for _, rule := range businessRules {
		out = append(out, rule(f)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Urgency != b.Urgency {
			return a.Urgency < b.Urgency
		}
		if a.BenefitCents != b.BenefitCents {
			return a.BenefitCents > b.BenefitCents
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.Ref < b.Ref
	})
	return out
}
