package advice

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/currency"
)

var today = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func ago(n int) time.Time { return today.AddDate(0, 0, -n) }

func facts(ps ...Product) *Facts {
	return &Facts{Today: today, From: ago(28), To: ago(1), Products: ps, Money: currency.For("USD").Cents,
		Recent: Period{NetCents: 1_000_000, CostCents: 600_000, CostKnown: true, Orders: 100, ListCents: 1_000_000},
		Prior:  Period{NetCents: 1_000_000, CostCents: 600_000, CostKnown: true, Orders: 100, ListCents: 1_000_000}}
}

// steady is a product no rule has anything to say about.
func steady() Product {
	return Product{ID: 1, Name: "Cola", Goods: true, PriceCents: 200, CostCents: 120, Stock: 60, DaysOnFile: 400,
		Recent:   Sales{Units: 56, NetCents: 11200, CostCents: 6720, CostKnown: true},
		Prior:    Sales{Units: 56, NetCents: 11200, CostCents: 6720, CostKnown: true},
		LastSold: ago(1), LastReceived: ago(10)}
}

// with changes the steady product. A test that says nothing about returns
// has none, so the sales alone are the net figures.
func with(change func(*Product)) Product {
	p := steady()
	change(&p)
	for _, s := range []*Sales{&p.Recent, &p.Prior} {
		if s.SoldUnits == 0 {
			s.SoldUnits = s.Units
		}
		if s.KeptUnits == 0 {
			s.KeptUnits, s.KeptNetCents, s.KeptCostCents = s.SoldUnits, s.NetCents, s.CostCents
		}
	}
	return p
}

func only(t *testing.T, items []Item, kind string) Item {
	t.Helper()
	if len(items) != 1 || items[0].Kind != kind {
		t.Fatalf("want only %s, got %+v", kind, items)
	}
	return items[0]
}

func TestSteadyBusinessGetsNoAdvice(t *testing.T) {
	if got := Recommend(facts(steady())); len(got) != 0 {
		t.Fatalf("a healthy business was given advice: %+v", got)
	}
	if got := Recommend(&Facts{Today: today, Money: currency.For("USD").Cents}); len(got) != 0 {
		t.Fatalf("an empty business was given advice: %+v", got)
	}
}

func TestProductRules(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		p       Product
		cents   int64
		urgency Urgency
		says    []string
	}{
		{"sold-below-cost", with(func(p *Product) { p.Recent.NetCents, p.PriceCents = 5600, 100 }), 1120, Now,
			[]string{"$1.00 a unit", "cost you $1.20"}},
		{"priced-below-cost", with(func(p *Product) { p.PriceCents = 100 }), 0, Soon, []string{"price is $1.00", "$1.20"}},
		// Store keeps 40%; this keeps 4%. Half of 40% is 20%: 120/0.8 = 150.
		// 150-125 = 25 cents x 560 = $140. (125-120)x560/30 = 93.3 -> 94.
		{"thin-margin", with(func(p *Product) {
			p.Recent = Sales{Units: 560, NetCents: 70000, CostCents: 67200, CostKnown: true}
			p.Prior, p.Stock, p.PriceCents = p.Recent, 600, 125
		}), 14000, Soon, []string{"you keep 4%", "you keep 40%", "$1.50", "at least 94 of the 560"}},
		{"missing-cost", with(func(p *Product) { p.CostCents, p.Recent.CostKnown, p.Recent.CostCents = 0, false, 0 }), 0, Soon, []string{"$112.00"}},
		// 120 -> 150 cents: 30 x 56 = $16.80, under the least shown, so no estimate.
		{"cost-rose", with(func(p *Product) {
			p.Purchases = []Purchase{{UnitCents: 150, On: ago(3)}, {UnitCents: 120, On: ago(40)}}
		}), 0, Soon,
			[]string{"$1.50", "$1.20", "25%", "40%"}},
		// 80 fewer units at 80 cents each.
		{"sales-fell", with(func(p *Product) {
			p.Prior = Sales{Units: 136, NetCents: 27200, CostCents: 16320, CostKnown: true}
		}), 6400, Soon, []string{"56 units", "136 units"}},
		{"many-returns", with(func(p *Product) {
			p.Recent.ReturnedUnits = 14
			p.Recent.SoldUnits, p.Recent.KeptUnits, p.Recent.KeptNetCents, p.Recent.KeptCostCents = 70, 70, 14000, 8400
		}), 0, Soon, []string{"14 units were refunded", "70 units sold"}},
		// 2 a day: 7 days' wait + 14 = 42. 80 cents x 14 a week.
		{"sold-out", with(func(p *Product) { p.Stock = 0 }), 1120, Now, []string{"14.0 a week", "7 days is assumed"}},
		// 10 left is 5 days, under the 7 to deliver: order 42-10.
		{"reorder", with(func(p *Product) { p.Stock = 10 }), 1120, Now, []string{"14.0 a week"}},
		// 300 is 150 days; beyond 60 days' 120 units, 180 x $1.20.
		{"too-much-stock", with(func(p *Product) { p.Stock = 300 }), 21600, Plan, []string{"180 units more than two months"}},
		{"not-selling", with(func(p *Product) {
			p.Recent, p.Prior, p.LastSold, p.LastReceived = Sales{CostKnown: true}, Sales{CostKnown: true}, ago(90), ago(100)
		}), 7200, Plan, []string{"last bought on Sep 24, 2026", "$72.00"}},
		// 60 + 240 coming = 150 days; 180 beyond 120.
		{"over-ordered", with(func(p *Product) { p.OnOrder = 240 }), 21600, Soon, []string{"150 days"}},
		{"counted-short", with(func(p *Product) { p.CountedShort, p.CountedShortEvents = 20, 1 }), 2400, Now, []string{"20 units fewer"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			it := only(t, Recommend(facts(tc.p)), tc.kind)
			if it.BenefitCents != tc.cents || it.Urgency != tc.urgency || it.Ref != 1 {
				t.Errorf("benefit %d urgency %d ref %d; want %d, %d, 1", it.BenefitCents, it.Urgency, it.Ref, tc.cents, tc.urgency)
			}
			for _, s := range tc.says {
				if !strings.Contains(it.Why+it.Limits, s) {
					t.Errorf("missing %q in %q / %q", s, it.Why, it.Limits)
				}
			}
			checkItem(t, it)
		})
	}
}

// checkItem holds for every item, whatever the rule.
func checkItem(t *testing.T, it Item) {
	t.Helper()
	if it.Title == "" || it.Do == "" || it.Why == "" || it.Limits == "" || it.URL == "" || it.Link == "" || len(it.Figures) == 0 || it.Group == "" {
		t.Errorf("incomplete item: %+v", it)
	}
	if (it.Benefit == "") != (it.BenefitCents == 0) || (it.Benefit == "") != (it.Basis == "") {
		t.Errorf("an estimate needs its amount and its basis: %+v", it)
	}
}

// Two items about one product must not pull in opposite directions.
func TestNoDiscountOnALoss(t *testing.T) {
	got := Recommend(facts(with(func(p *Product) { p.Stock, p.Recent.NetCents = 300, 5600 })))
	if len(got) != 2 || got[0].Kind != "sold-below-cost" || got[1].Kind != "too-much-stock" || strings.Contains(got[1].Do, "offer") || strings.Contains(got[1].Do, "discount") {
		t.Fatalf("%+v", got)
	}
}

func TestOrderQuantitySubtractsWhatIsComing(t *testing.T) {
	p := with(func(p *Product) { p.Stock, p.OnOrder, p.Unsent, p.LeadDays = 4, 6, 2, 10 })
	// 2 a day for 10 + 14 days is 48, less 4 and 6. The draft was never sent.
	it := only(t, Recommend(facts(p)), "reorder")
	if !strings.Contains(it.Do, "About 38 units are needed. That is about $45.60 at the cost on file. You already have an order for 2 units that hasn't been sent") || !strings.Contains(it.Why, "delivery time on file is 10 days") {
		t.Fatalf("%q / %q", it.Do, it.Why)
	}
	p.OnOrder = 100
	if got := Recommend(facts(p)); len(got) != 0 {
		t.Fatalf("enough is on its way: %+v", got)
	}
}

func TestThinRecordsGiveNoFigure(t *testing.T) {
	for name, p := range map[string]Product{
		"too new to have a pace":  with(func(p *Product) { p.Stock, p.DaysOnFile = 0, 5 }),
		"sold too few":            with(func(p *Product) { p.Stock, p.Recent.Units = 0, 4; p.Prior = p.Recent }),
		"a cost missing on sales": with(func(p *Product) { p.Recent.CostKnown, p.Recent.CostCents = false, 0 }),
		"one delivery":            with(func(p *Product) { p.Purchases = []Purchase{{UnitCents: 900, On: ago(1)}} }),
		"old deliveries": with(func(p *Product) {
			p.Purchases = []Purchase{{UnitCents: 190, On: ago(70)}, {UnitCents: 120, On: ago(90)}}
		}),
	} {
		if got := Recommend(facts(p)); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// One missing cost anywhere means the store's own margin is unknown.
	f := facts(with(func(p *Product) { p.Recent.NetCents = 7000 }))
	f.Recent.CostKnown = false
	for _, it := range Recommend(f) {
		if it.Kind == "thin-margin" || it.Kind == "margin-fell" {
			t.Errorf("judged against an unknown margin: %+v", it)
		}
	}
}

func TestCheaperSupplier(t *testing.T) {
	p := with(func(p *Product) {
		p.Recent = Sales{Units: 560, NetCents: 112000, CostCents: 67200, CostKnown: true}
		p.Prior, p.Stock = p.Recent, 600
		p.Purchases = []Purchase{{SupplierID: 1, Supplier: "Acme", UnitCents: 120, On: ago(5)}, {SupplierID: 2, Supplier: "Best", UnitCents: 100, On: ago(50)}, {SupplierID: 1, Supplier: "Acme", UnitCents: 118, On: ago(60)}}
	})
	it := only(t, Recommend(facts(p)), "cheaper-supplier")
	if it.BenefitCents != 11200 || !strings.HasPrefix(it.Title, "Best charged you less") {
		t.Fatalf("%+v", it)
	}
	checkItem(t, it)
	p.Purchases[1].On = ago(200) // too old to rely on
	if got := Recommend(facts(p)); len(got) != 0 {
		t.Fatalf("an old price was used: %+v", got)
	}
	p.Purchases[1] = Purchase{SupplierID: 0, Supplier: "", UnitCents: 50, On: ago(1)} // no supplier recorded
	for _, it := range Recommend(facts(p)) {
		if it.Kind == "cheaper-supplier" {
			t.Fatalf("a delivery without a supplier was compared: %+v", it)
		}
	}
}

func TestBusinessRules(t *testing.T) {
	f := facts()
	f.Recent.CostCents, f.Recent.DiscountCents = 650_000, 60_000 // 40% -> 35%, 0% -> 6%
	f.Books = &Books{Month: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), OperatingCents: 500_000,
		SalesCents: 1_000_000, GrossCents: 400_000, GrossKnown: true, SoldBefore: true, DaysWithSales: 25,
		Accounts: []Account{{ID: 9, Name: "Electricity", Cents: 90_000, AvgCents: 60_000, Months: 3},
			{ID: 8, Name: "Insurance", Cents: 90_000, AvgCents: 10_000, Months: 1}}}
	f.Debtors = []Debtor{{ID: 4, Name: "Rosa Diaz", Invoices: 2, OverdueCents: 30_000, OldestDays: 12}, {ID: 5, Name: "Small", Invoices: 1, OverdueCents: 100, OldestDays: 1}}
	f.LateOrders = []Order{{ID: 3, Number: 12, Supplier: "Acme", DaysLate: 1, Units: 40, CostCents: 4800}}
	f.Waste = []Waste{{ProductID: 7, Name: "Milk", Units: 12, CostCents: 3600, CostKnown: true}, {ProductID: 6, Name: "Eggs", Units: 99}}
	want := map[string]int64{"margin-fell": 50_000, "discounts-grew": 60_000, "break-even": 100_000, "expense-rose": 30_000,
		"overdue": 30_000, "late-order": 0, "waste": 3600}
	got := Recommend(f)
	if len(got) != len(want) {
		t.Fatalf("got %d items: %+v", len(got), got)
	}
	for _, it := range got {
		if c, ok := want[it.Kind]; !ok || it.BenefitCents != c {
			t.Errorf("%s: %d, want %d", it.Kind, it.BenefitCents, c)
		}
		if it.Kind == "break-even" && (!strings.Contains(it.Why, "need sales of $12,500.00") || !strings.Contains(it.Do, "$500.00 on each day you open")) {
			t.Errorf("break-even: %q", it.Why)
		}
		checkItem(t, it)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Urgency < got[i-1].Urgency {
			t.Fatal("less urgent items came first")
		}
	}
	f.Books.GrossCents = 500_000 // exactly covered
	for _, it := range Recommend(f) {
		if it.Kind == "break-even" {
			t.Fatal("covered expenses were called short")
		}
	}
}

func TestQuietHours(t *testing.T) {
	f := facts()
	for h := 9; h <= 13; h++ {
		f.Hours = append(f.Hours, Hour{Hour: h, Orders: 50, NetCents: 100_000, CostCents: 60_000, CostKnown: true, StaffMinutes: 1200, Days: 20})
	}
	if got := Recommend(f); len(got) != 0 {
		t.Fatalf("even hours: %+v", got)
	}
	f.Hours[0].NetCents, f.Hours[0].CostCents = 5000, 3000 // $20 over 20 hours
	it := only(t, Recommend(f), "quiet-hour")
	if it.Ref != 9 || !strings.Contains(it.Why, "brought in $1.00") || !strings.HasPrefix(it.Title, "9 AM to 10 AM") {
		t.Fatalf("%+v", it)
	}
	checkItem(t, it)
	f.Hours[2].CostKnown = false
	if got := Recommend(f); len(got) != 0 {
		t.Fatalf("hours compared with a cost missing: %+v", got)
	}
}

func TestCompareDay(t *testing.T) {
	money := currency.For("USD").Cents
	day := func(net, orders int64) Totals {
		return Totals{Period: Period{NetCents: net, CostCents: net / 2, CostKnown: true, Orders: orders}, CollectedCents: net, Traded: orders > 0, Whole: true}
	}
	before := []Totals{day(10000, 10), day(12000, 12), day(8000, 8), day(0, 0)} // the closed day is left out
	state := func(cs []Change, label string) Change {
		for _, c := range cs {
			if c.Label == label {
				return c
			}
		}
		t.Fatalf("no %s", label)
		return Change{}
	}
	for _, tc := range []struct {
		net  int64
		want string
	}{{20000, "better"}, {5000, "worse"}, {12000, "steady"}, {8100, "steady"}} {
		c := state(CompareDay(day(tc.net, 10), before, money, 1), "Sales, without tax")
		if c.State != tc.want || c.Usual != "$100.00" {
			t.Errorf("%d: %+v, want %s", tc.net, c, tc.want)
		}
	}
	if c := state(CompareDay(day(1, 1), before[:2], money, 1), "Sales, without tax"); c.State != "" || c.Usual != "" {
		t.Errorf("judged on two days: %+v", c)
	}
	if NoComparison(CompareDay(day(1, 1), before[:2], money, 1), Day) == "" || NoComparison(CompareDay(day(1, 1), before, money, 1), Day) != "" {
		t.Error("the brief doesn't say when it can't compare")
	}
	if c := state(CompareDay(day(20000, 10), before, money, 1), paymentsLabel); c.State != "" || c.Usual != "" || c.Now != "$200.00" {
		t.Errorf("payments compared by the hour: %+v", c)
	}
	unknown := day(20000, 10)
	unknown.CostKnown = false
	if c := state(CompareDay(unknown, before, money, 1), "Gross profit"); c.Now != "Unknown" || c.State != "" {
		t.Errorf("unknown profit shown: %+v", c)
	}
	more := day(10000, 10)
	more.DiscountCents = 5000
	if c := state(ComparePeriods(more, day(10000, 10), money, 1), "Discounts given"); c.State != "worse" {
		t.Errorf("more discounts: %+v", c)
	}
}

func TestNextSteps(t *testing.T) {
	money := currency.For("USD").Cents
	if got := NextSteps(Tomorrow{Date: today}, nil, money); len(got) != 0 {
		t.Fatalf("steps from no records: %+v", got)
	}
	// A business that doesn't use the schedule isn't told it is empty.
	if got := NextSteps(Tomorrow{Date: today, UsualDays: 4, UsualCents: 100}, nil, money); len(got) != 0 {
		t.Fatalf("schedule nagging: %+v", got)
	}
	got := NextSteps(Tomorrow{Date: today, UsesSchedule: true, UsualDays: 4, UsualCents: 50000, Deliveries: 1, TasksDue: 2, InvoicesDue: 1, InvoicesCents: 1000, PickupsOpen: 3},
		[]Item{{Title: "A", Do: "Do a.", Urgency: Now}, {Title: "Later", Do: "x", Urgency: Plan}}, money)
	var all []string
	for _, s := range got {
		all = append(all, s.Text)
	}
	want := "Nobody is on the schedule for Wednesday. You usually sell about $500.00 that day.|Get 3 online orders ready.|Have someone ready to receive 1 delivery, and record what arrives.|A. Do a.|Expect payment: 1 invoice is due, worth $10.00.|Finish 2 tasks due that day."
	if s := strings.Join(all, "|"); s != want {
		t.Fatalf("got  %s\nwant %s", s, want)
	}
}

// The cases an independent review proved wrong before release (#1468).
func TestReviewedCases(t *testing.T) {
	kinds := func(p Product) map[string]Item {
		out := map[string]Item{}
		for _, it := range Recommend(facts(p)) {
			out[it.Kind] = it
		}
		return out
	}
	// 10 mugs at $10 that cost $6; 5 came back damaged, so their cost stays.
	mug := with(func(p *Product) {
		p.PriceCents, p.CostCents, p.Stock = 1000, 600, 20
		p.Recent = Sales{Units: 5, ReturnedUnits: 5, NetCents: 5000, CostCents: 6000, CostKnown: true, SoldUnits: 10, KeptUnits: 10, KeptNetCents: 10000, KeptCostCents: 6000}
		p.Prior = p.Recent
	})
	if got := kinds(mug); got["sold-below-cost"].Kind != "" || got["thin-margin"].Kind != "" || got["many-returns"].Kind == "" {
		t.Errorf("damaged returns: %+v", got)
	}
	// Sold at $5 against $6, and the price is $9 now: no cause is invented.
	it := kinds(with(func(p *Product) {
		p.PriceCents, p.CostCents = 900, 600
		p.Recent.NetCents, p.Recent.CostCents = 28000, 33600
	}))["sold-below-cost"]
	if it.Urgency != Soon || !strings.Contains(it.Do, "nothing more to do") || strings.Contains(it.Do, "Raise") || !strings.Contains(it.Benefit, "lost") {
		t.Errorf("fixed price: %+v", it)
	}
	// 12-packs at $60 with a $10 shelf price: never suggest less than $10.
	it = kinds(with(func(p *Product) {
		p.PriceCents, p.CostCents = 1000, 490
		p.Recent = Sales{Units: 120, NetCents: 60000, CostCents: 58800, CostKnown: true}
	}))["thin-margin"]
	if it.Kind == "" || !strings.HasPrefix(it.Do, "Leave the price") || it.Benefit != "" {
		t.Errorf("packs: %+v", it)
	}
	// A dish or a service has a stock number that means nothing.
	for name, p := range map[string]Product{
		"none left":   with(func(p *Product) { p.Goods, p.Stock = false, 0 }),
		"a big count": with(func(p *Product) { p.Goods, p.Stock, p.CountedShort = false, 9999, 135 }),
	} {
		if got := kinds(p); len(got) != 0 {
			t.Errorf("not goods, %s: %+v", name, got)
		}
	}
	// A huge order nobody has sent, and four left: one message, not two.
	if got := kinds(with(func(p *Product) { p.Stock, p.Unsent = 4, 600 })); len(got) != 1 || !strings.Contains(got["reorder"].Do, "set it to what you need") {
		t.Errorf("unsent order: %+v", got)
	}
	// The newest delivery names nobody and was cheaper than both.
	if got := kinds(with(func(p *Product) {
		p.Recent = Sales{Units: 560, NetCents: 112000, CostCents: 67200, CostKnown: true}
		p.Prior, p.Stock = p.Recent, 600
		p.Purchases = []Purchase{{SupplierID: 0, Supplier: "", UnitCents: 90, On: ago(1)}, {SupplierID: 1, Supplier: "Acme", UnitCents: 120, On: ago(5)}, {SupplierID: 2, Supplier: "Best", UnitCents: 100, On: ago(50)}}
	})); got["cheaper-supplier"].Kind != "" {
		t.Errorf("unnamed supplier: %+v", got)
	}
	// A first month, or one with few days of sales, isn't judged.
	b := Books{Month: ago(40), OperatingCents: 500_000, SalesCents: 100_000, GrossCents: 40_000, GrossKnown: true, SoldBefore: true, DaysWithSales: 25}
	for i, change := range []func(*Books){func(b *Books) { b.SoldBefore = false }, func(b *Books) { b.DaysWithSales = 9 }} {
		c := b
		change(&c)
		f := facts()
		f.Books = &c
		if got := Recommend(f); len(got) != 0 {
			t.Errorf("partial month %d: %+v", i, got)
		}
	}
	// At 8 AM the last four Wednesdays had no sale yet either. That is a
	// fair comparison, not a missing one.
	money := currency.For("USD").Cents
	quiet := Totals{Traded: true, Period: Period{CostKnown: true}}
	cs := CompareDay(Totals{Period: Period{CostKnown: true}}, []Totals{quiet, quiet, quiet, quiet}, money, 1)
	if NoComparison(cs, Day) != "" || cs[0].State != "steady" {
		t.Errorf("a slow morning: %+v", cs[0])
	}
}

func TestCountedShort(t *testing.T) {
	start, end := ago(28), ago(0)
	c := func(days int, change int64) CountMove { return CountMove{change, true, ago(days)} }
	fix := func(days int, change int64) CountMove { return CountMove{change, false, ago(days)} }
	for name, tc := range map[string]struct {
		moves       []CountMove
		short, more int64
	}{
		"a loss":                           {[]CountMove{c(10, -5)}, 5, 0},
		"a miscount put right":             {[]CountMove{c(10, 20), c(9, -20)}, 0, 0},
		"miscounted before the period":     {[]CountMove{c(40, 20), c(9, -20)}, 0, 0},
		"a surplus, then a loss":           {[]CountMove{c(20, 20), c(8, -10)}, 10, 20},
		"found again by a count":           {[]CountMove{c(10, -9), c(5, 2)}, 7, 0},
		"found again by a correction":      {[]CountMove{c(10, -5), fix(9, 5)}, 0, 0},
		"a correction before says nothing": {[]CountMove{fix(11, 5), c(10, -5)}, 5, 0},
		"lost before the period":           {[]CountMove{c(40, -50)}, 0, 0},
		"a correction down isn't a count":  {[]CountMove{fix(10, -5)}, 0, 0},
		"counted today":                    {[]CountMove{c(0, -5)}, 0, 0},
	} {
		if short, more, _ := CountedShort(tc.moves, start, end); short != tc.short || more != tc.more {
			t.Errorf("%s: %d missing and %d over, want %d and %d", name, short, more, tc.short, tc.more)
		}
	}
}

// Sentences a second independent review proved untrue (#1561).
func TestSecondReviewedCases(t *testing.T) {
	kinds := func(p Product) map[string]Item {
		out := map[string]Item{}
		for _, it := range Recommend(facts(p)) {
			out[it.Kind] = it
		}
		return out
	}
	// 20 sold, then 22, while 14 old ones came back: sales went up.
	if got := kinds(with(func(p *Product) {
		p.Recent = Sales{Units: 8, ReturnedUnits: 14, SoldUnits: 22, NetCents: 1600, CostCents: 960, CostKnown: true}
		p.Prior = Sales{Units: 20, SoldUnits: 20, NetCents: 4000, CostCents: 2400, CostKnown: true}
	})); got["sales-fell"].Kind != "" {
		t.Errorf("returns were taken for fewer sales: %+v", got["sales-fell"])
	}
	it := kinds(with(func(p *Product) { p.CostCents = 0 }))["missing-cost"]
	if strings.Contains(it.Why, "nobody can say") {
		t.Errorf("those sales had a cost: %q", it.Why)
	}
	it = kinds(with(func(p *Product) {
		p.Purchases = []Purchase{{UnitCents: 5.4, On: ago(3)}, {UnitCents: 4.6, On: ago(40)}}
	}))["cost-rose"]
	if !strings.Contains(it.Why, "$0.0540") || !strings.Contains(it.Why, "$0.0460") {
		t.Errorf("costs under a cent: %q", it.Why)
	}
	if it = kinds(with(func(p *Product) { p.Stock = 1 }))["reorder"]; it.Title != "Cola will run out within a day" {
		t.Errorf("%q", it.Title)
	}
	// Units on open orders are part of the pace.
	if it = kinds(with(func(p *Product) { p.Recent.OpenUnits, p.Stock = 56, 20 }))["reorder"]; !strings.Contains(it.Why, "28.0 a week") {
		t.Errorf("open orders: %+v", it)
	}
	money := currency.For("USD").Cents
	young := Totals{Period: Period{NetCents: 1, Orders: 1, CostKnown: true}, Traded: true}
	if NoComparison(ComparePeriods(young, young, money, 1), Week) == "" {
		t.Error("a new shop's first days were compared with a whole week")
	}
}

// Stock nobody has counted says nothing about buying, waste or money tied up
// (#1650).
func TestNotCountedStockGivesNoStockAdvice(t *testing.T) {
	for name, p := range map[string]Product{
		"none left, and it sells": with(func(p *Product) { p.Stock = 0 }),
		"a reorder level and no sales": with(func(p *Product) {
			p.Stock, p.ReorderLevel, p.Recent, p.Prior = 0, 5, Sales{CostKnown: true}, Sales{CostKnown: true}
		}),
		"an order coming": with(func(p *Product) { p.Stock, p.OnOrder = 0, 600 }),
	} {
		p.NotCounted = true
		if got := Recommend(facts(p)); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
