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
	return Product{ID: 1, Name: "Cola", PriceCents: 200, CostCents: 120, Stock: 60, DaysOnFile: 400,
		Recent:   Sales{Units: 56, NetCents: 11200, CostCents: 6720, CostKnown: true},
		Prior:    Sales{Units: 56, NetCents: 11200, CostCents: 6720, CostKnown: true},
		LastSold: ago(1), LastReceived: ago(10)}
}

func with(change func(*Product)) Product { p := steady(); change(&p); return p }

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
		{"sold-below-cost", with(func(p *Product) { p.Recent.NetCents = 5600 }), 1120, Now,
			[]string{"$1.00 a unit", "cost you $1.20", "price on file, $2.00, is above cost"}},
		{"priced-below-cost", with(func(p *Product) { p.PriceCents = 100 }), 0, Soon, []string{"price is $1.00", "$1.20"}},
		// Store keeps 40%; this keeps 4%. Half of 40% is 20%: 120/0.8 = 150.
		// 150-125 = 25 cents x 560 = $140. (125-120)x560/30 = 93.3 -> 94.
		{"thin-margin", with(func(p *Product) {
			p.Recent = Sales{Units: 560, NetCents: 70000, CostCents: 67200, CostKnown: true}
			p.Prior, p.Stock = p.Recent, 600
		}), 14000, Soon, []string{"You keep 4%", "you keep 40%", "$1.50", "at least 94 of the 560"}},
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
		{"many-returns", with(func(p *Product) { p.Recent.ReturnedUnits = 14 }), 0, Soon, []string{"14 units were refunded", "70 units sold"}},
		// 2 a day: 7 days' wait + 14 = 42. 80 cents x 14 a week.
		{"sold-out", with(func(p *Product) { p.Stock = 0 }), 1120, Now, []string{"14.0 a week", "7 days is assumed"}},
		// 10 left is 5 days, under the 7 to deliver: order 42-10.
		{"reorder", with(func(p *Product) { p.Stock = 10 }), 1120, Now, []string{"14.0 a week"}},
		// 300 is 150 days; beyond 60 days' 120 units, 180 x $1.20.
		{"too-much-stock", with(func(p *Product) { p.Stock = 300 }), 21600, Plan, []string{"180 units more than two months"}},
		{"not-selling", with(func(p *Product) {
			p.Recent, p.Prior, p.LastSold, p.LastReceived = Sales{CostKnown: true}, Sales{CostKnown: true}, ago(90), ago(100)
		}), 7200, Plan, []string{"last sold on Sep 24, 2026", "$72.00"}},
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
	if len(got) != 2 || got[0].Kind != "sold-below-cost" || got[1].Kind != "too-much-stock" || strings.Contains(got[1].Do, "offer") {
		t.Fatalf("%+v", got)
	}
}

func TestOrderQuantitySubtractsWhatIsComing(t *testing.T) {
	p := with(func(p *Product) { p.Stock, p.OnOrder, p.InDraftOrders, p.LeadDays = 4, 6, 2, 10 })
	// 2 a day for 10 + 14 days is 48, less 4, 6 and 2.
	it := only(t, Recommend(facts(p)), "reorder")
	if !strings.Contains(it.Do, "36 units") || !strings.Contains(it.Why, "delivery time on file is 10 days") {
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
		p.Purchases = []Purchase{{1, "Acme", 120, ago(5)}, {2, "Best", 100, ago(50)}, {1, "Acme", 118, ago(60)}}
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
	p.Purchases[1] = Purchase{0, "", 50, ago(1)} // no supplier recorded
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
		SalesCents: 1_000_000, GrossCents: 400_000, GrossKnown: true,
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
		if it.Kind == "break-even" && !strings.Contains(it.Why, "need sales of $12,500.00") {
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
		return Totals{Period: Period{NetCents: net, CostCents: net / 2, CostKnown: true, Orders: orders}, CollectedCents: net}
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
		c := state(CompareDay(day(tc.net, 10), before, money), "Sales, without tax")
		if c.State != tc.want || c.Usual != "$100.00" {
			t.Errorf("%d: %+v, want %s", tc.net, c, tc.want)
		}
	}
	if c := state(CompareDay(day(1, 1), before[:2], money), "Sales, without tax"); c.State != "" || c.Usual != "" {
		t.Errorf("judged on two days: %+v", c)
	}
	if NoComparison(CompareDay(day(1, 1), before[:2], money), Day) == "" || NoComparison(CompareDay(day(1, 1), before, money), Day) != "" {
		t.Error("the brief doesn't say when it can't compare")
	}
	if c := state(CompareDay(day(20000, 10), before, money), paymentsLabel); c.State != "" || c.Usual != "" || c.Now != "$200.00" {
		t.Errorf("payments compared by the hour: %+v", c)
	}
	unknown := day(20000, 10)
	unknown.CostKnown = false
	if c := state(CompareDay(unknown, before, money), "Gross profit"); c.Now != "Unknown" || c.State != "" {
		t.Errorf("unknown profit shown: %+v", c)
	}
	more := day(10000, 10)
	more.DiscountCents = 5000
	if c := state(ComparePeriods(more, day(10000, 10), money), "Discounts given"); c.State != "worse" {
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
