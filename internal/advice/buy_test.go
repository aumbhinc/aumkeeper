package advice

import "testing"

// The plan orders what the reorder rules say, less what is already in an
// unsent order, soonest to run out first.
func TestBuyPlan(t *testing.T) {
	low := func(id int, name string, stock int64, change func(*Product)) Product {
		return with(func(p *Product) {
			p.ID, p.Name, p.Stock, p.LeadDays = id, name, stock, 7
			if change != nil {
				change(p)
			}
		})
	}
	f := facts(
		low(1, "Plenty", 60, nil),
		low(2, "Cola", 10, func(p *Product) { // 2 a day: 42 for 21 days, less 10
			p.Purchases = []Purchase{{SupplierID: 1, Supplier: "Hill", UnitCents: 100, PackUnits: 12, PackCents: 1200, On: ago(5)},
				{SupplierID: 2, Supplier: "Gulf", UnitCents: 94, PackUnits: 1, PackCents: 94, On: ago(20)},
				{SupplierID: 1, Supplier: "Hill", UnitCents: 50, On: ago(40)}, // only the last price counts
				{SupplierID: 3, Supplier: "Closed", UnitCents: 10, On: ago(41)},
				{SupplierID: 0, UnitCents: 1, On: ago(42)}}
		}),
		low(3, "Water", 0, func(p *Product) { // Gulf is cheaper, but by less than 5%
			p.Purchases = []Purchase{{SupplierID: 1, Supplier: "Hill", UnitCents: 100, On: ago(5)}, {SupplierID: 2, Supplier: "Gulf", UnitCents: 97, On: ago(20)}}
		}),
		low(4, "On its way", 2, func(p *Product) { p.OnOrder = 40 }),
		low(5, "In a draft", 10, func(p *Product) { p.Unsent = 5 }),
		low(6, "All in a draft", 10, func(p *Product) { p.Unsent = 32 }),
		low(7, "New", 0, func(p *Product) { p.DaysOnFile = 3 }),
		low(8, "Never counted", 0, func(p *Product) { p.NotCounted = true }),
		low(9, "A dish", 0, func(p *Product) { p.Goods = false }),
		low(11, "Bought without an order", 8, func(p *Product) {
			p.Purchases = []Purchase{{UnitCents: 40, On: ago(3)}, {SupplierID: 1, Supplier: "Hill", UnitCents: 100, On: ago(5)}}
		}),
		low(12, "From afar", 12, func(p *Product) { // Slow is cheaper, but it would be sold out for weeks
			p.Purchases = []Purchase{{SupplierID: 1, Supplier: "Hill", UnitCents: 100, On: ago(5)}, {SupplierID: 4, Supplier: "Slow", UnitCents: 80, On: ago(9)}}
		}),
		low(13, "Worth the wait", 62, func(p *Product) { // 31 days left, and Slow takes 30: 2 a day for 44 days
			p.Purchases = []Purchase{{SupplierID: 1, Supplier: "Hill", UnitCents: 100, On: ago(5)}, {SupplierID: 4, Supplier: "Slow", UnitCents: 80, On: ago(9)}}
		}),
		low(10, "Old price", 1, func(p *Product) {
			p.Purchases = []Purchase{{SupplierID: 1, Supplier: "Hill", UnitCents: 100, On: ago(181)}}
		}),
	)
	lines, covered, unjudged := BuyPlan(f, map[int]int{1: 7, 2: 7, 4: 30})
	type want struct {
		id        int
		units     int64
		days      int
		suggested int
	}
	wants := []want{{3, 42, 0, 1}, {10, 41, 0, 0}, {11, 34, 4, 1}, {2, 32, 5, 2}, {5, 27, 5, 0}, {12, 30, 6, 1}, {13, 26, 31, 4}}
	if covered != 1 || unjudged != 1 || len(lines) != len(wants) {
		t.Fatalf("%d covered, %d unjudged, lines %+v", covered, unjudged, lines)
	}
	for i, w := range wants {
		if l := lines[i]; l.ProductID != w.id || l.Units != w.units || l.DaysLeft != w.days || l.Suggested != w.suggested {
			t.Errorf("line %d: %+v, want %+v", i, l, w)
		}
	}
	cola := lines[3]
	if len(cola.Offers) != 2 || cola.Offers[0].Supplier != "Gulf" || cola.Offers[1].UnitCents != 100 {
		t.Errorf("cola's offers: %+v", cola.Offers)
	}
	// 32 units are 3 cases of 12 at Hill, and 32 single units at Gulf.
	if hill, _ := cola.Offer(1); hill.Packs(32) != 3 || hill.PackCents != 1200 {
		t.Errorf("Hill: %d cases, %d cents", hill.Packs(32), hill.PackCents)
	}
	if gulf, _ := cola.Offer(2); gulf.Packs(32) != 32 || gulf.PackCents != 94 {
		t.Errorf("Gulf: %d, %d cents", gulf.Packs(32), gulf.PackCents)
	}
	if _, ok := cola.Offer(3); ok {
		t.Error("a supplier that is archived has an offer")
	}
	if o := lines[2].Unnamed; o == nil || o.UnitCents != 40 || cola.Unnamed != nil {
		t.Errorf("the last delivery without a supplier: %+v, cola's %+v", o, cola.Unnamed)
	}
	// Another supplier's delivery time asks for another quantity.
	afar := lines[5]
	if days, known := afar.Lead(4); days != 30 || !known || afar.Need(4) != 76 {
		t.Errorf("from Slow: %d days, %d units", days, afar.Need(4))
	}
}
