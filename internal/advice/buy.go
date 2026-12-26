package advice

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// The buying plan (#1730) is the reorder rules as a list an owner can order
// from: what to buy, how many, and from whom. It uses the same pace and the
// same quantity rule as the recommendations. They take the delivery time of
// the last order's supplier; the plan takes the one it says to order from.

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

// BuyLine is one product to order.
type BuyLine struct {
	ProductID int
	Name      string
	Units     int64 // to order now from Suggested: Need(Suggested)
	Stock     int64
	OnOrder   int64 // on its way
	Unsent    int64 // in orders not sent yet
	PerWeek   string
	DaysLeft  int // of stock alone; 0 when it is sold out
	// Offers are the suppliers it was bought from lately, cheapest first.
	// Suggested is the one to order from, 0 with none on record: the last
	// one, or another that charged at least 5% less and delivers as soon, or
	// before stock runs out.
	Offers    []Offer
	Suggested int
	// Unnamed is the last delivery when it named no supplier, nil otherwise.
	Unnamed   *Offer
	CostCents int64 // a unit's cost on file, 0 for none

	product *Product
	rate    float64
	leads   map[int]int
}

// Offer is the offer of a supplier. ok is false when it has none.
func (l BuyLine) Offer(supplier int) (Offer, bool) {
	i := slices.IndexFunc(l.Offers, func(o Offer) bool { return o.SupplierID == supplier })
	if i < 0 {
		return Offer{}, false
	}
	return l.Offers[i], true
}

// Lead is how many days a delivery from a supplier takes. known is false when
// that is not on file and a time is assumed. Without a supplier it is the last
// order's.
func (l BuyLine) Lead(supplier int) (n int, known bool) {
	n, ok := l.leads[supplier]
	if !ok {
		n = l.product.LeadDays
	}
	if n <= 0 {
		return assumedLead, false
	}
	return n, true
}

// left is how many days stock and what is on its way last.
func (l BuyLine) left() float64 { return float64(max(l.Stock, 0)+l.OnOrder) / l.rate }

// Need is how many units to order from a supplier: enough for its delivery
// time and coverDays more, less what is already in an unsent order.
func (l BuyLine) Need(supplier int) int64 {
	days, _ := l.Lead(supplier)
	return min(max(quantityFor(l.product, l.rate, days)-l.Unsent, 0), maxBuyUnits)
}

// BuyPlan is what to order now, soonest to run out first. leads holds every
// supplier that can still be ordered from, with its delivery time in days, 0
// for none on file. covered is how many products are running low but have
// enough in orders not sent yet, and unjudged how many on the shelf are too
// new, or sold too little, to say anything about.
func BuyPlan(f *Facts, leads map[int]int) (lines []BuyLine, covered, unjudged int) {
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
		b := BuyLine{ProductID: p.ID, Name: p.Name, Stock: p.Stock, OnOrder: p.OnOrder, Unsent: p.Unsent, PerWeek: perWeek(rate),
			DaysLeft: int(float64(max(p.Stock, 0)) / rate), CostCents: p.CostCents, product: p, rate: rate, leads: leads}
		b.offers(f.Today)
		b.Units = b.Need(b.Suggested)
		days, _ := b.Lead(b.Suggested)
		switch soon := float64(days + reviewDays); {
		case b.left() >= soon:
		case b.Units == 0 || b.left()+float64(b.Unsent)/rate >= soon:
			covered++
		default:
			lines = append(lines, b)
		}
	}
	slices.SortStableFunc(lines, func(a, b BuyLine) int {
		return cmp.Or(cmp.Compare(a.left(), b.left()), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ProductID, b.ProductID))
	})
	return lines, covered, unjudged
}

// offers fills in the latest price of each supplier in the last supplierDays,
// and which one to order from.
func (l *BuyLine) offers(today time.Time) {
	seen := map[int]bool{}
	var last Offer
	for i, b := range l.product.Purchases { // newest first
		if b.UnitCents <= 0 || today.Sub(b.On) > supplierDays*24*time.Hour {
			continue
		}
		o := Offer{SupplierID: b.SupplierID, Supplier: b.Supplier, UnitCents: b.UnitCents, PackUnits: max(b.PackUnits, 1), PackCents: b.PackCents, On: b.On}
		if o.PackCents <= 0 {
			o.PackCents = cents(b.UnitCents * float64(o.PackUnits))
		}
		if i == 0 && b.SupplierID == 0 {
			l.Unnamed = &o
		}
		if _, active := l.leads[b.SupplierID]; !active || seen[b.SupplierID] {
			continue
		}
		seen[b.SupplierID] = true
		if last.SupplierID == 0 {
			last = o
		}
		l.Offers = append(l.Offers, o)
	}
	if len(l.Offers) == 0 {
		return
	}
	slices.SortStableFunc(l.Offers, func(a, b Offer) int { return cmp.Compare(a.UnitCents, b.UnitCents) })
	l.Suggested = last.SupplierID
	usual, _ := l.Lead(last.SupplierID)
	for _, o := range l.Offers { // cheapest first
		if o.UnitCents > last.UnitCents*0.95 {
			break
		}
		if days, _ := l.Lead(o.SupplierID); days <= usual || float64(days) <= l.left() {
			l.Suggested = o.SupplierID
			break
		}
	}
}
