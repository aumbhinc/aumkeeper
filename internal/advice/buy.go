package advice

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// The buying plan (#1730) is the reorder rules as a list an owner can order
// from: what to buy, how many, and from whom. It uses the same pace, the same
// delivery time and the same quantity as the recommendations, so the two
// never disagree.

// maxBuyUnits is the most of one product the plan suggests.
const maxBuyUnits = 1_000_000

// Offer is what one supplier last charged for a product.
type Offer struct {
	SupplierID int
	Supplier   string
	UnitCents  float64 // cents a unit
	// PackUnits is how many units came in a case, 1 for single units, and
	// PackCents what the case cost.
	PackUnits int
	PackCents int64
	On        time.Time
}

// Packs is how many whole cases units come to, rounded up.
func (o Offer) Packs(units int64) int64 {
	size := int64(max(o.PackUnits, 1))
	return (units + size - 1) / size
}

// Cost is what that many units come to in whole cases, in cents.
func (o Offer) Cost(units int64) int64 { return o.Packs(units) * o.PackCents }

// BuyLine is one product to order.
type BuyLine struct {
	ProductID int
	Name      string
	Units     int64 // to order now, less what is already in an unsent order
	Stock     int64
	OnOrder   int64 // on its way
	Unsent    int64 // in orders not sent yet
	PerWeek   string
	DaysLeft  int // of stock alone; 0 when it is sold out
	LeadDays  int
	LeadKnown bool
	// Offers are the suppliers it was bought from lately, cheapest first.
	// Suggested is the one to order from, 0 with none on record: the last
	// one, or another that charged at least 5% less.
	Offers    []Offer
	Suggested int
	CostCents int64 // a unit's cost on file, 0 for none
}

// Offer is the offer of a supplier. ok is false when it has none.
func (l BuyLine) Offer(supplier int) (Offer, bool) {
	i := slices.IndexFunc(l.Offers, func(o Offer) bool { return o.SupplierID == supplier })
	if i < 0 {
		return Offer{}, false
	}
	return l.Offers[i], true
}

// BuyPlan is what to order now, soonest to run out first. active says which
// suppliers can still be ordered from. unjudged is how many products on the
// shelf are too new, or sold too little, to say anything about.
func BuyPlan(f *Facts, active map[int]bool) (lines []BuyLine, unjudged int) {
	type due struct {
		BuyLine
		left float64
	}
	var out []due
	for i := range f.Products {
		p := &f.Products[i]
		if !p.onShelf() {
			continue
		}
		rate, ok := f.rate(p)
		if !ok {
			unjudged++
			continue
		}
		l, _ := lead(p)
		left := float64(max(p.Stock, 0)+p.OnOrder) / rate
		n := min(orderQuantity(p, rate)-p.Unsent, maxBuyUnits)
		if left >= float64(l+reviewDays) || n <= 0 {
			continue
		}
		b := BuyLine{ProductID: p.ID, Name: p.Name, Units: n, Stock: p.Stock, OnOrder: p.OnOrder, Unsent: p.Unsent,
			PerWeek: perWeek(rate), DaysLeft: int(float64(max(p.Stock, 0)) / rate), LeadDays: l, LeadKnown: p.LeadDays > 0, CostCents: p.CostCents}
		b.Offers, b.Suggested = offers(f, p, active)
		out = append(out, due{b, left})
	}
	slices.SortStableFunc(out, func(a, b due) int {
		return cmp.Or(cmp.Compare(a.left, b.left), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ProductID, b.ProductID))
	})
	for _, d := range out {
		lines = append(lines, d.BuyLine)
	}
	return lines, unjudged
}

// offers are the latest price of each supplier in the last supplierDays.
func offers(f *Facts, p *Product, active map[int]bool) (out []Offer, suggested int) {
	seen := map[int]bool{}
	var last Offer
	for _, b := range p.Purchases { // newest first
		if !active[b.SupplierID] || seen[b.SupplierID] || b.UnitCents <= 0 || f.Today.Sub(b.On) > supplierDays*24*time.Hour {
			continue
		}
		seen[b.SupplierID] = true
		o := Offer{SupplierID: b.SupplierID, Supplier: b.Supplier, UnitCents: b.UnitCents, PackUnits: max(b.PackUnits, 1), PackCents: b.PackCents, On: b.On}
		if o.PackCents <= 0 {
			o.PackCents = cents(b.UnitCents * float64(o.PackUnits))
		}
		if last.SupplierID == 0 {
			last = o
		}
		out = append(out, o)
	}
	if len(out) == 0 {
		return nil, 0
	}
	slices.SortStableFunc(out, func(a, b Offer) int { return cmp.Compare(a.UnitCents, b.UnitCents) })
	if out[0].UnitCents <= last.UnitCents*0.95 {
		return out, out[0].SupplierID
	}
	return out, last.SupplierID
}
