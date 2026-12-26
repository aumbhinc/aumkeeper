package advice

import "fmt"

// Gap is a kind of record that is missing, and what it would let the owner
// see (#1572). It is guidance, never a finding about the business.
type Gap struct {
	Title, Unlocks string
	// Have and Need are how far along it is; Need is 0 when it isn't counted.
	Have, Need int
	URL, Link  string
}

// Progress is "6 of 20", or "" when it isn't counted.
func (g Gap) Progress() string {
	if g.Need == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d", g.Have, g.Need)
}

// Gaps lists what is missing, the most useful first. It asks only for what
// this kind of business has: nobody who sells no goods is told to record
// deliveries, and nobody without staff to use the time clock.
func Gaps(f *Facts) []Gap {
	if len(f.Products) == 0 {
		return []Gap{{Title: "Add what you sell", Unlocks: "Everything here is worked out for each product, dish or service. Start with the few you sell most.",
			URL: "/addproduct", Link: "Add the first one"}}
	}
	var out []Gap
	if n := int(f.Recent.Orders); n < minOrders {
		out = append(out, Gap{Title: "Record each sale", Have: n, Need: minOrders,
			Unlocks: "With 20 sales in four weeks, this page can compare each product with your whole business.",
			URL:     "/addorder", Link: "Record a sale"})
	}
	sold, costed, goods, bought := 0, 0, 0, 0
	for i := range f.Products {
		p := &f.Products[i]
		if p.Recent.SoldUnits > 0 {
			sold++
			if p.CostCents > 0 {
				costed++
			}
		}
		if p.Goods {
			goods++
			if len(p.Purchases) > 0 {
				bought++
			}
		}
	}
	if costed < sold {
		out = append(out, Gap{Title: "Add what each one costs you", Have: costed, Need: sold,
			Unlocks: "Without its cost, nobody can say what you earn on something. For a service, that is what you pay for materials or help. A cost counts from the next sale on.",
			URL:     "/products", Link: "Open products"})
	}
	if f.Books == nil {
		out = append(out, Gap{Title: "Enter last month's bills",
			Unlocks: "With rent, power and wages in your books, this page can show whether sales covered them and which one grew.",
			URL:     "/ledger", Link: "Open the ledger"})
	}
	if goods > 0 && bought == 0 {
		out = append(out, Gap{Title: "Record a delivery with its cost",
			Unlocks: "Two deliveries of the same product show whether its cost is rising, or whether another supplier is cheaper.",
			URL:     "/purchasing", Link: "Open purchasing"})
	}
	var minutes int64
	for _, h := range f.Hours {
		minutes += h.StaffMinutes
	}
	if f.ActiveStaff > 0 && minutes == 0 {
		out = append(out, Gap{Title: "Have your team clock in",
			Unlocks: "Hours worked beside sales show which part of the day pays for itself.",
			URL:     "/timeclock", Link: "Open the time clock"})
	}
	return out
}
