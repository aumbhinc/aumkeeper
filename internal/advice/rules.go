package advice

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Thresholds. Each is the least a rule needs before it speaks. They are
// plain judgement calls, set so that a handful of sales or a few cents
// never makes a recommendation.
const (
	minUnits      = 5    // units sold before a product's margin is judged
	minTrendUnits = 10   // units in the earlier period before a fall is one
	minOrders     = 20   // orders before the whole business is judged
	minDaysOnFile = 14   // days before a sales rate is used
	minValueCents = 2000 // the smallest estimate worth showing ($20)
	minStockCents = 5000 // the smallest stock value worth freeing ($50)
	reviewDays    = 7    // how often an owner is assumed to order
	assumedLead   = 7    // days to deliver when the supplier's isn't on file
	coverDays     = 14   // days of sales a delivery should last
	minSalesDays  = 10   // days with sales before a month is judged
	tooMuchDays   = 120  // days of cover that count as too much
	keepDays      = 60   // days of cover kept when stock is judged too much
	notSoldDays   = 60   // days without a sale before stock is called still
	supplierDays  = PriceDays
	monthDays     = 365.0 / 12
)

// onShelf is set when the stock number is known and means things on a shelf.
// The rules that read stock as a quantity on hand need both.
func (p *Product) onShelf() bool { return p.Goods && !p.NotCounted }

func productURL(id int) string { return fmt.Sprintf("/products/%d", id) }

func units(n int64) string {
	if n == 1 {
		return "1 unit"
	}
	return fmt.Sprintf("%d units", n)
}

func days(n int) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

func date(t time.Time) string { return t.Format("Jan 2, 2006") }

func pct(part, whole int64) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}

func percent(v float64) string { return fmt.Sprintf("%.0f%%", v) }

// roundUp is a/b rounded up, for positive b.
func roundUp(a, b float64) int64 { return int64(math.Ceil(a/b - 1e-9)) }

func (f *Facts) period() Figure {
	return Figure{"Period", date(f.From) + " to " + date(f.To)}
}

// rate is units sold a day, from the days the product has been on file.
// ok is false when it is too new or sold too little to say.
func (f *Facts) rate(p *Product) (perDay float64, ok bool) {
	// What was sold in the period, less what came back of it.
	sold := p.Recent.SoldUnits - p.Recent.OwnReturnedUnits + p.Recent.OpenUnits
	if p.DaysOnFile < minDaysOnFile || sold < minUnits {
		return 0, false
	}
	return float64(sold) / float64(min(p.DaysOnFile, WindowDays)), true
}

// each is what a unit sold for and cost, in cents, from the sales alone.
func (s Sales) each() (price, cost float64, ok bool) {
	if s.KeptUnits <= 0 || !s.CostKnown {
		return 0, 0, false
	}
	return float64(s.KeptNetCents) / float64(s.KeptUnits), float64(s.KeptCostCents) / float64(s.KeptUnits), true
}

// unitGross is what a unit sold earned after its cost, in cents.
func unitGross(s Sales) (float64, bool) {
	price, cost, ok := s.each()
	return price - cost, ok
}

// unitMoney shows a price a unit. One that isn't a whole number of cents is
// shown to a hundredth of one, or two different prices could look the same.
func (f *Facts) unitMoney(v float64) string {
	if part := int64(math.Round(v*100)) % 100; part != 0 && v < 1000 {
		return fmt.Sprintf("%s%02d", f.Money(int64(math.Round(v*100))/100), part)
	}
	return f.Money(cents(v))
}

// UnitMoney is unitMoney for a page.
func (f *Facts) UnitMoney(v float64) string { return f.unitMoney(v) }

func cents(v float64) int64 { return int64(math.Round(v)) }

func perWeek(rate float64) string { return fmt.Sprintf("%.1f a week", rate*7) }

// soldBelowCost: what customers really paid did not cover the cost. It says
// so as a fact about those sales. Whether it is still happening depends on
// the price and cost on file now, and why it happened isn't in the records.
func soldBelowCost(f *Facts, p *Product) *Item {
	price, cost, ok := p.Recent.each()
	loss := p.Recent.KeptCostCents - p.Recent.KeptNetCents
	if !ok || loss < f.small(100) {
		return nil
	}
	costNow := p.CostCents
	if costNow <= 0 {
		costNow = cents(cost)
	}
	it := &Item{Kind: "sold-below-cost", Ref: p.ID, Group: GroupProfit, Urgency: Now,
		Title: p.Name + " is selling for less than it costs you",
		Do:    "Raise the price, or check that the cost on file is right.",
		Why: fmt.Sprintf("In the last four weeks you took in %s a unit, after discounts, and each unit had cost you %s.",
			f.Money(cents(price)), f.Money(cents(cost))),
		Figures: []Figure{f.period(), {"Sold", units(p.Recent.KeptUnits)}, {"Taken in, without tax", f.Money(p.Recent.KeptNetCents)},
			{"What they cost", f.Money(p.Recent.KeptCostCents)}, {"Price on file now", f.Money(p.PriceCents)}, {"Cost on file now", f.Money(costNow)}},
		Benefit: "about " + f.Money(loss) + " every four weeks", BenefitCents: loss,
		Basis:  "The loss on these sales over the last four weeks. Selling at cost would end it.",
		Limits: "If the product brings customers in for other things, selling it at a loss may be on purpose. Sales refunded in full, with the goods back in stock, aren't counted.",
		URL:    productURL(p.ID), Link: "Open the product"}
	if p.PriceCents > costNow {
		it.Urgency = Soon
		it.Title = p.Name + " sold for less than it cost you"
		it.Do = "If you have changed its price or cost since, there is nothing more to do. Otherwise look for discounts and pack prices that go below cost."
		it.Why += " The price on file now is above the cost on file, so a single unit at full price does make money."
		it.Benefit = f.Money(loss) + " lost in the last four weeks"
		it.Basis = "What those units cost, less what you took in for them."
	}
	return it
}

// pricedBelowCost: nothing lost yet, but the next sale will be.
func pricedBelowCost(f *Facts, p *Product) *Item {
	if p.CostCents <= 0 || p.PriceCents <= 0 || p.PriceCents > p.CostCents || p.Stock <= 0 {
		return nil
	}
	if s := p.Recent; s.CostKnown && s.KeptCostCents-s.KeptNetCents >= f.small(100) {
		return nil // soldBelowCost already says it, with real sales
	}
	what := "less than"
	if p.PriceCents == p.CostCents {
		what = "no more than"
	}
	return &Item{Kind: "priced-below-cost", Ref: p.ID, Group: GroupProfit, Urgency: Soon, Size: p.CostCents - p.PriceCents,
		Title:   p.Name + " is priced at " + what + " it cost you",
		Do:      "Check the price and the cost before the next sale.",
		Why:     fmt.Sprintf("The price is %s and the cost on file is %s. You have %s to sell.", f.Money(p.PriceCents), f.Money(p.CostCents), units(p.Stock)),
		Figures: []Figure{{"Price", f.Money(p.PriceCents)}, {"Cost", f.Money(p.CostCents)}, {"In stock", units(p.Stock)}},
		Limits:  "One of the two may simply be a typing mistake. No benefit is estimated.",
		URL:     productURL(p.ID), Link: "Open the product"}
}

// thinMargin compares a product with the business's own margin, not with a
// number from somewhere else.
func thinMargin(f *Facts, p *Product) *Item {
	s := p.Recent
	gross, known := f.Recent.Gross()
	if !known || f.Recent.Orders < minOrders || f.Recent.NetCents <= 0 || gross <= 0 {
		return nil
	}
	avgPrice, avgCost, ok := s.each()
	if !ok || s.KeptUnits < minUnits || avgPrice <= avgCost || avgCost <= 0 {
		return nil
	}
	if now := float64(p.CostCents); now > 0 && math.Abs(now-avgCost) > 0.05*avgCost {
		return nil // the cost has changed since: these sales don't show today's margin
	}
	store, own := pct(gross, f.Recent.NetCents), (avgPrice-avgCost)/avgPrice*100
	target := store / 2
	if own >= target {
		return nil
	}
	raised := math.Ceil(avgCost/(1-target/100) - 1e-9)
	gain := int64((raised - avgPrice) * float64(s.KeptUnits))
	if gain < f.small(minValueCents) {
		return nil
	}
	it := &Item{Kind: "thin-margin", Ref: p.ID, Group: GroupProfit, Urgency: Soon,
		Title: p.Name + " earns much less than the rest of your store",
		Why: fmt.Sprintf("After its cost you keep %s of what it sells for. Across everything you sell, you keep %s.",
			percent(own), percent(store)),
		Figures: []Figure{f.period(), {"Sold", units(s.KeptUnits)}, {"Average paid a unit", f.Money(cents(avgPrice))},
			{"Average cost a unit", f.Money(cents(avgCost))}, {"Price on file", f.Money(p.PriceCents)}},
		URL: productURL(p.ID), Link: "Open the product"}
	if int64(raised) <= p.PriceCents {
		// The price on file is fine; what people pay is not that price.
		it.Do = "Leave the price. Check its pack prices, wholesale price and discounts instead."
		it.Why += fmt.Sprintf(" The price on file is %s, but the average paid was %s.", f.Money(p.PriceCents), f.Money(cents(avgPrice)))
		it.Limits = "No benefit is estimated. A pack or a regular customer's price may be worth it for the volume. If you raised the price in the last four weeks, this may already be fixed."
		return it
	}
	// The units that must still sell for the higher price to earn as much.
	keep := roundUp((avgPrice-avgCost)*float64(s.KeptUnits), raised-avgCost)
	it.Do = fmt.Sprintf("Consider a price near %s, or ask the supplier for a better cost.", f.Money(int64(raised)))
	it.Why += fmt.Sprintf(" At about %s you would keep %s, half your store's usual.", f.Money(int64(raised)), percent(target))
	it.Benefit, it.BenefitCents = "up to "+f.Money(gain)+" every four weeks", gain
	it.Basis = fmt.Sprintf("The difference a unit, times the %s sold in the last four weeks.", units(s.KeptUnits))
	it.Limits = fmt.Sprintf("Some customers may buy less at a higher price. You would still earn as much as now if you sold at least %d of the %d.", keep, s.KeptUnits)
	return it
}

// missingCost: profit can't be known for it.
func missingCost(f *Facts, p *Product) *Item {
	if p.CostCents > 0 || p.Recent.SoldUnits < 1 || p.Recent.NetCents < f.small(minValueCents) {
		return nil
	}
	why := fmt.Sprintf("It brought in %s in the last four weeks, but without its cost nobody can say what you earned on it, or on the business as a whole.", f.Money(p.Recent.NetCents))
	if p.Recent.CostKnown {
		why = fmt.Sprintf("It brought in %s in the last four weeks. Those sales had a cost, but there is none on file now, so the next ones won't count toward your profit.", f.Money(p.Recent.NetCents))
	}
	return &Item{Kind: "missing-cost", Ref: p.ID, Group: GroupProfit, Urgency: Soon, Size: p.Recent.SoldUnits,
		Title:   p.Name + " has no cost on file",
		Do:      "Add what you pay for it. New sales will then count toward your profit.",
		Why:     why,
		Figures: []Figure{f.period(), {"Sold", units(p.Recent.SoldUnits)}, {"Taken in, less refunds, without tax", f.Money(p.Recent.NetCents)}},
		Limits:  "Sales already made keep the cost they had when they were rung up. If it is a service that costs you nothing, you can leave this.",
		URL:     productURL(p.ID), Link: "Add the cost"}
}

// costRose compares the last two deliveries that carried a cost.
func costRose(f *Facts, p *Product) *Item {
	if len(p.Purchases) < 2 || p.PriceCents <= 0 {
		return nil
	}
	now, was := p.Purchases[0], p.Purchases[1]
	if now.SupplierID != was.SupplierID && now.SupplierID != 0 && was.SupplierID != 0 {
		return nil // another supplier's price is not a rise: see cheaperSupplier
	}
	if was.UnitCents <= 0 || now.UnitCents < was.UnitCents*1.05 || f.Today.Sub(now.On) > 60*24*time.Hour {
		return nil
	}
	if now.UnitCents >= float64(p.PriceCents) {
		return nil // pricedBelowCost or soldBelowCost says it more plainly
	}
	extra := now.UnitCents - was.UnitCents
	it := &Item{Kind: "cost-rose", Ref: p.ID, Group: GroupProfit, Urgency: Soon,
		Title: fmt.Sprintf("%s now costs you %s more", p.Name, percent(extra/was.UnitCents*100)),
		Do:    "Decide whether to raise the price, ask the supplier, or accept the smaller margin.",
		Why: fmt.Sprintf("The last delivery cost %s a unit, the one before %s. At today's price of %s you keep %s of it instead of %s.",
			f.unitMoney(now.UnitCents), f.unitMoney(was.UnitCents), f.Money(p.PriceCents),
			percent((1-now.UnitCents/float64(p.PriceCents))*100), percent((1-was.UnitCents/float64(p.PriceCents))*100)),
		Figures: []Figure{{"Delivery on " + date(now.On), f.unitMoney(now.UnitCents) + " a unit"},
			{"Delivery on " + date(was.On), f.unitMoney(was.UnitCents) + " a unit"}, {"Price now", f.Money(p.PriceCents)}},
		Limits: "It compares two deliveries. A small order or a one-time freight charge can make one look dear.",
		URL:    productURL(p.ID), Link: "Open the product"}
	if rate, ok := f.rate(p); ok {
		if worth := int64(extra * rate * WindowDays); worth >= f.small(minValueCents) {
			it.Benefit, it.BenefitCents = "about "+f.Money(worth)+" every four weeks", worth
			it.Basis = fmt.Sprintf("The rise a unit, times %s sold in four weeks at the current pace.", units(int64(math.Round(rate*WindowDays))))
		}
	}
	return it
}

// salesFell compares two periods of four whole weeks.
func salesFell(f *Facts, p *Product) *Item {
	if p.DaysOnFile < 2*WindowDays || p.Prior.SoldUnits < minTrendUnits || p.Stock <= 0 {
		return nil // too new, too few, or sold out, which soldOut reports
	}
	recent := p.Recent.SoldUnits + p.Recent.OpenUnits
	drop := p.Prior.SoldUnits - recent
	if float64(drop) < 0.4*float64(p.Prior.SoldUnits) {
		return nil
	}
	it := &Item{Kind: "sales-fell", Ref: p.ID, Group: GroupProfit, Urgency: Soon,
		Title: p.Name + " is selling much less than it was",
		Do:    "Check that it is on the shelf, priced right and easy to find, before you buy more.",
		Why: fmt.Sprintf("You sold %s in the last four weeks and %s in the four weeks before. You have %s in stock, so it isn't sold out now.",
			units(recent), units(p.Prior.SoldUnits), units(p.Stock)),
		Figures: []Figure{{"Last four weeks", units(recent)}, {"Four weeks before", units(p.Prior.SoldUnits)}, {"In stock", units(p.Stock)}},
		Limits:  "A season, a holiday, or some days out of stock can explain it. The records can't tell which.",
		URL:     productURL(p.ID), Link: "Open the product"}
	if g, ok := unitGross(p.Prior); ok && g > 0 {
		if worth := int64(g * float64(drop)); worth >= f.small(minValueCents) {
			it.Benefit, it.BenefitCents = "up to "+f.Money(worth)+" every four weeks", worth
			it.Basis = "The units no longer sold, times what each earned you before."
		}
	}
	return it
}

func manyReturns(f *Facts, p *Product) *Item {
	back := p.Recent.ReturnedUnits
	sold := p.Recent.SoldUnits
	if back < 3 || float64(back) < 0.1*float64(sold) {
		return nil
	}
	return &Item{Kind: "many-returns", Ref: p.ID, Group: GroupProfit, Urgency: Soon, Size: back,
		Title:   p.Name + " keeps coming back",
		Do:      "Read the refund reasons, look at the stock you have left, and raise it with the supplier if it is faulty.",
		Why:     fmt.Sprintf("%s were refunded against %s sold in the last four weeks.", units(back), units(sold)),
		Figures: []Figure{f.period(), {"Sold", units(sold)}, {"Refunded", units(back)}},
		Limits:  "A refund can also be for an earlier sale. Voided sales aren't counted.",
		URL:     productURL(p.ID), Link: "Open the product"}
}

func lead(p *Product) (n int, note string) {
	if p.LeadDays > 0 {
		return p.LeadDays, fmt.Sprintf("Your supplier's delivery time on file is %s.", days(p.LeadDays))
	}
	return assumedLead, fmt.Sprintf("No delivery time is on file, so %s is assumed.", days(assumedLead))
}

// orderQuantity is what to order so that stock lasts through the delivery,
// the wait and coverDays more, less what is on its way. An order that
// hasn't been sent isn't: the supplier has never seen it.
func orderQuantity(p *Product, rate float64) int64 {
	l, _ := lead(p)
	return quantityFor(p, rate, l)
}

// quantityFor is orderQuantity for a delivery that takes days.
func quantityFor(p *Product, rate float64, days int) int64 {
	return max(roundUp(rate*float64(days+coverDays), 1)-p.Stock-p.OnOrder, 0)
}

func (f *Facts) buyFigures(p *Product, rate float64) []Figure {
	sold := units(p.Recent.SoldUnits)
	if p.Recent.OwnReturnedUnits > 0 {
		sold += ", " + units(p.Recent.OwnReturnedUnits) + " came back"
	}
	fig := []Figure{f.period(), {"Sold", sold}}
	if p.Recent.OpenUnits > 0 {
		fig = append(fig, Figure{"On orders not handed over yet", units(p.Recent.OpenUnits)})
	}
	fig = append(fig, Figure{"Pace", perWeek(rate)}, Figure{"In stock", units(p.Stock)})
	if p.OnOrder > 0 {
		fig = append(fig, Figure{"Already on order", units(p.OnOrder)})
	}
	if p.Unsent > 0 {
		fig = append(fig, Figure{"In orders not sent yet", units(p.Unsent)})
	}
	return fig
}

func (f *Facts) costOf(p *Product, n int64) string {
	if p.CostCents <= 0 {
		return ""
	}
	return " That is about " + f.Money(n*p.CostCents) + " at the cost on file."
}

// order says how many to order. With an order that hasn't been sent there
// is one thing to do about it, so that nobody orders twice.
func (f *Facts) order(p *Product, n int64) string {
	if p.Unsent == 0 {
		return fmt.Sprintf("Order about %s.%s", units(n), f.costOf(p, n))
	}
	return fmt.Sprintf("About %s are needed.%s You already have an order for %s that hasn't been sent: set it to what you need, then send it.",
		units(n), f.costOf(p, n), units(p.Unsent))
}

const rateLimits = " Days when it was out of stock make the pace look slower than it is, and a season or an event can change it."

// soldOut: it sells, there is none.
func soldOut(f *Facts, p *Product) *Item {
	if !p.onShelf() {
		return nil
	}
	if p.Stock > 0 {
		return nil
	}
	rate, ok := f.rate(p)
	if !ok {
		return nil
	}
	n := orderQuantity(p, rate)
	_, note := lead(p)
	it := &Item{Kind: "sold-out", Ref: p.ID, Group: GroupBuying, Urgency: Now, Since: p.ArrivedAt,
		Title:   p.Name + " is sold out, and customers buy it",
		Figures: f.buyFigures(p, rate),
		Limits:  "If the shelf isn't really empty, count it first." + rateLimits,
		URL:     "/purchasing", Link: "Open purchasing"}
	switch {
	case n > 0:
		it.Do = f.order(p, n)
		it.Why = fmt.Sprintf("It sells about %s and there is none left. %s That many covers the wait and %s after it.", perWeek(rate), note, days(coverDays))
	default:
		it.Do = "Check when the delivery is due. Enough is already on its way."
		it.Why = fmt.Sprintf("It sells about %s and there is none left.", perWeek(rate))
	}
	if g, ok := unitGross(p.Recent); ok && g > 0 {
		if worth := int64(g * rate * 7); worth > 0 {
			it.Benefit, it.BenefitCents = "about "+f.Money(worth)+" for each week it is missing", worth
			it.Basis = "The current pace, times what each unit has earned you."
		}
	}
	return it
}

// reorder: it will run out before a delivery could arrive.
func reorder(f *Facts, p *Product) *Item {
	if !p.onShelf() {
		return nil
	}
	if p.Stock <= 0 {
		return nil
	}
	rate, ok := f.rate(p)
	if !ok {
		return nil
	}
	l, note := lead(p)
	left := float64(p.Stock+p.OnOrder) / rate
	n := orderQuantity(p, rate)
	if left >= float64(l+reviewDays) || n <= 0 {
		return nil
	}
	urgency := Soon
	if p.OnOrder == 0 && left < float64(l) {
		urgency = Now
	}
	title := p.Name + " will run out in about " + days(int(float64(p.Stock)/rate))
	if float64(p.Stock) < rate {
		title = p.Name + " will run out within a day"
	}
	it := &Item{Kind: "reorder", Ref: p.ID, Group: GroupBuying, Urgency: urgency, Since: p.ArrivedAt,
		Title: title,
		Do:    f.order(p, n),
		Why: fmt.Sprintf("It sells about %s and you have %s. %s The quantity covers the wait and %s after it, less what is already on its way.",
			perWeek(rate), units(p.Stock), note, days(coverDays)),
		Figures: f.buyFigures(p, rate),
		Limits:  "Suppliers may only sell whole cases." + rateLimits,
		URL:     "/purchasing", Link: "Open purchasing"}
	if g, ok := unitGross(p.Recent); ok && g > 0 {
		if worth := int64(g * rate * 7); worth > 0 {
			it.Benefit, it.BenefitCents = "about "+f.Money(worth)+" for each week it would be missing", worth
			it.Basis = "The current pace, times what each unit has earned you."
		}
	}
	return it
}

// tooMuchStock: it sells, but there is far more than needed.
func tooMuchStock(f *Facts, p *Product) *Item {
	if !p.onShelf() {
		return nil
	}
	rate, ok := f.rate(p)
	if !ok || p.CostCents <= 0 || p.DaysOnFile < WindowDays {
		return nil
	}
	cover := float64(p.Stock) / rate
	if cover < tooMuchDays {
		return nil
	}
	extra := p.Stock - roundUp(rate*keepDays, 1)
	tied := extra * p.CostCents
	if tied < f.small(minStockCents) {
		return nil
	}
	return &Item{Kind: "too-much-stock", Ref: p.ID, Group: GroupBuying, Urgency: Plan,
		Title: fmt.Sprintf("You have about %d months of %s", int(cover/monthDays), p.Name),
		Do:    "Don't buy more for now, and check any standing order for it.",
		Why: fmt.Sprintf("It sells about %s and you have %s. That is %s more than two months need.",
			perWeek(rate), units(p.Stock), units(extra)),
		Figures: append(f.buyFigures(p, rate), Figure{"Cost on file", f.Money(p.CostCents)}),
		Benefit: f.Money(tied) + " in cash, once", BenefitCents: tied,
		Basis:  "The stock beyond two months of sales, at the cost on file. It is money you already spent, not extra profit.",
		Limits: "If you bought ahead for a season or a supplier's deal, this is what you planned.",
		URL:    productURL(p.ID), Link: "Open the product"}
}

// notSelling: money in stock that nobody has bought for a while.
func notSelling(f *Facts, p *Product) *Item {
	if !p.onShelf() {
		return nil
	}
	if p.Stock <= 0 || p.CostCents <= 0 || p.DaysOnFile < notSoldDays {
		return nil
	}
	since := p.LastReceived
	if p.LastSold.After(since) {
		since = p.LastSold
	}
	still := p.DaysOnFile
	if !since.IsZero() {
		still = int(f.Today.Sub(since).Hours() / 24)
	}
	tied := p.Stock * p.CostCents
	if still < notSoldDays || tied < f.small(minStockCents) {
		return nil
	}
	last := "It has never sold here."
	if !p.LastSold.IsZero() {
		last = "It was last bought on " + date(p.LastSold) + "."
	}
	return &Item{Kind: "not-selling", Ref: p.ID, Group: GroupBuying, Urgency: Plan,
		Title:   p.Name + " isn't selling",
		Do:      "Move it where people see it, discount it, return it to the supplier if you can, and don't reorder.",
		Why:     fmt.Sprintf("%s You hold %s that cost you %s.", last, units(p.Stock), f.Money(tied)),
		Figures: []Figure{{"In stock", units(p.Stock)}, {"Cost on file", f.Money(p.CostCents) + " a unit"}, {"Days without a sale or delivery", days(still)}},
		Benefit: "up to " + f.Money(tied) + " in cash, once", BenefitCents: tied,
		Basis:  "The stock at the cost on file, if all of it sold at cost. At a discount it would be less.",
		Limits: "Sales made outside AumKeeper aren't seen here. If the shelf is empty, the count is wrong, not the product.",
		URL:    productURL(p.ID), Link: "Open the product"}
}

// overOrdered: what is still to come would make it too much.
func overOrdered(f *Facts, p *Product) *Item {
	if !p.onShelf() {
		return nil
	}
	coming := p.OnOrder + p.Unsent
	rate, ok := f.rate(p)
	if !ok || coming <= 0 || p.CostCents <= 0 || p.DaysOnFile < WindowDays {
		return nil
	}
	if soldOut(f, p) != nil || reorder(f, p) != nil {
		return nil // it is needed: those say how many, and what to do with an unsent order
	}
	cover := float64(p.Stock+coming) / rate
	extra := min(coming, p.Stock+coming-roundUp(rate*keepDays, 1))
	if cover < tooMuchDays || extra*p.CostCents < f.small(minStockCents) {
		return nil
	}
	tied := extra * p.CostCents
	return &Item{Kind: "over-ordered", Ref: p.ID, Group: GroupBuying, Urgency: Soon,
		Title:   "More " + p.Name + " is ordered or planned than you need",
		Do:      fmt.Sprintf("Cut the order by about %s before it ships.", units(extra)),
		Why:     fmt.Sprintf("With what is coming you would hold about %s of sales at the current pace of %s.", days(int(cover)), perWeek(rate)),
		Figures: f.buyFigures(p, rate),
		Benefit: f.Money(tied) + " kept in cash", BenefitCents: tied,
		Basis:  "The units beyond two months of sales, at the cost on file.",
		Limits: "A supplier's minimum, a deal or a coming season can be a good reason to keep it." + rateLimits,
		URL:    "/purchasing", Link: "Open purchasing"}
}

// cheaperSupplier compares recorded deliveries of the same product.
func cheaperSupplier(f *Facts, p *Product) *Item {
	latest := map[int]Purchase{}
	var current Purchase
	for _, b := range p.Purchases { // newest first
		if b.SupplierID == 0 || b.UnitCents <= 0 || f.Today.Sub(b.On) > supplierDays*24*time.Hour {
			continue
		}
		if current.SupplierID == 0 {
			current = b
		}
		if _, seen := latest[b.SupplierID]; !seen {
			latest[b.SupplierID] = b
		}
	}
	best := current
	for _, b := range latest {
		if b.UnitCents < best.UnitCents || (b.UnitCents == best.UnitCents && b.SupplierID < best.SupplierID) {
			best = b
		}
	}
	if last := p.Purchases; len(last) > 0 && last[0].SupplierID == 0 && last[0].UnitCents <= best.UnitCents {
		return nil // the newest delivery names no supplier and cost no more
	}
	if best.SupplierID == current.SupplierID || best.UnitCents > current.UnitCents*0.95 {
		return nil
	}
	rate, ok := f.rate(p)
	if !ok {
		return nil
	}
	saving := int64((current.UnitCents - best.UnitCents) * rate * WindowDays)
	if saving < f.small(minValueCents) {
		return nil
	}
	return &Item{Kind: "cheaper-supplier", Ref: p.ID, Group: GroupBuying, Urgency: Soon,
		Title: best.Supplier + " charged you less for " + p.Name,
		Do:    "Ask both suppliers for today's price before the next order.",
		Why: fmt.Sprintf("Your last delivery with a supplier recorded came from %s at %s a unit. %s charged %s a unit.",
			current.Supplier, f.unitMoney(current.UnitCents), best.Supplier, f.unitMoney(best.UnitCents)),
		Figures: []Figure{{current.Supplier + ", " + date(current.On), f.unitMoney(current.UnitCents) + " a unit"},
			{best.Supplier + ", " + date(best.On), f.unitMoney(best.UnitCents) + " a unit"}, {"Pace", perWeek(rate)}},
		Benefit: "about " + f.Money(saving) + " every four weeks", BenefitCents: saving,
		Basis:  "The difference a unit, times four weeks of sales at the current pace.",
		Limits: "These are past prices. Delivery charges, minimum orders and quality aren't in the records, and neither is the supplier of a delivery entered without an order.",
		URL:    "/purchasing", Link: "Open purchasing"}
}

// countedShort: a shelf count found less than the records say, and nobody
// recorded why.
func countedShort(f *Facts, p *Product) *Item {
	if !p.onShelf() {
		return nil
	}
	if p.CountedShort < 1 || p.CostCents <= 0 {
		return nil
	}
	loss := p.CountedShort * p.CostCents
	if loss < f.small(minValueCents) {
		return nil
	}
	it := &Item{Kind: "counted-short", Ref: p.ID, Group: GroupStock, Urgency: Now,
		Title: fmt.Sprintf("%s of %s went missing", units(p.CountedShort), p.Name),
		Do:    "Look at sales, deliveries and waste for it since the last count. If you find nothing, count it weekly for a while.",
		Why:   fmt.Sprintf("Shelf counts in the last four weeks found %s fewer than your records, after any corrections since.", units(p.CountedShort)),
		Figures: []Figure{f.period(), {"Missing after counts", units(p.CountedShort)}, {"Counts that changed the stock", fmt.Sprint(p.CountedShortEvents)},
			{"Cost on file", f.Money(p.CostCents) + " a unit"}},
		Benefit: f.Money(loss) + " lost so far", BenefitCents: loss,
		Basis:  "The missing units at the cost on file.",
		Limits: "A delivery entered twice, a wrong correction, a sale not rung up or a counting mistake looks the same as theft. The records don't point to anyone.",
		URL:    productURL(p.ID), Link: "See its stock history"}
	if p.CountedMore > 0 {
		it.Figures = append(it.Figures, Figure{"Found over the records", units(p.CountedMore)})
		it.Why += fmt.Sprintf(" Counts in the same time also found %s more than the records, which may be part of the same mistake.", units(p.CountedMore))
	}
	return it
}

func marginFell(f *Facts) []Item {
	now, ok1 := f.Recent.Gross()
	was, ok2 := f.Prior.Gross()
	if !ok1 || !ok2 || f.Recent.Orders < minOrders || f.Prior.Orders < minOrders || f.Recent.NetCents <= 0 || f.Prior.NetCents <= 0 {
		return nil
	}
	a, b := pct(now, f.Recent.NetCents), pct(was, f.Prior.NetCents)
	worth := int64((b - a) / 100 * float64(f.Recent.NetCents))
	if b-a < 2 || worth < f.small(minValueCents) {
		return nil
	}
	return []Item{{Kind: "margin-fell", Group: GroupProfit, Urgency: Soon,
		Title: "You are keeping less of each sale",
		Do:    "Look at the products below that sell under cost, at a thin margin, or whose cost rose.",
		Why:   fmt.Sprintf("Of every sale you kept %.1f%% after the cost of the goods in the last four weeks, and %.1f%% in the four weeks before.", a, b),
		Figures: []Figure{{"Gross profit, last four weeks", f.Money(now) + " on " + f.Money(f.Recent.NetCents)},
			{"Gross profit, four weeks before", f.Money(was) + " on " + f.Money(f.Prior.NetCents)}},
		Benefit: "about " + f.Money(worth) + " every four weeks", BenefitCents: worth,
		Basis:  "The difference in margin, times the last four weeks' sales.",
		Limits: "Selling more of a low-margin product lowers the average even when nothing is wrong. Rent, wages and other expenses aren't in it.",
		URL:    "/executive#gross-profit", Link: "Open the report"}}
}

func discountsGrew(f *Facts) []Item {
	if f.Recent.Orders < minOrders || f.Prior.Orders < minOrders {
		return nil
	}
	a, b := pct(f.Recent.DiscountCents, f.Recent.ListCents), pct(f.Prior.DiscountCents, f.Prior.ListCents)
	worth := int64((a - b) / 100 * float64(f.Recent.ListCents))
	if a < 3 || a-b < 2 || worth < f.small(minValueCents) {
		return nil
	}
	return []Item{{Kind: "discounts-grew", Group: GroupProfit, Urgency: Soon,
		Title: "Discounts are taking more of your sales",
		Do:    "Check who gives discounts and why. Keep the ones that bring people back.",
		Why:   fmt.Sprintf("Discounts came to %.1f%% of sales in the last four weeks, up from %.1f%% in the four weeks before.", a, b),
		Figures: []Figure{{"Discounts, last four weeks", f.Money(f.Recent.DiscountCents)},
			{"Discounts, four weeks before", f.Money(f.Prior.DiscountCents)}},
		Benefit: "up to " + f.Money(worth) + " every four weeks", BenefitCents: worth,
		Basis:  "The rise in discounts, at the last four weeks' sales.",
		Limits: "Some of those sales may not have happened without the discount. Wholesale and pack prices aren't counted as discounts.",
		URL:    "/orders", Link: "Open sales"}}
}

// breakEven compares recorded sales with what covers the posted expenses.
func breakEven(f *Facts) []Item {
	b := f.Books
	if b == nil || b.OperatingCents <= 0 || !b.GrossKnown || b.SalesCents <= 0 || b.GrossCents <= 0 ||
		!b.SoldBefore || b.DaysWithSales < minSalesDays { // a first or partial month says nothing about a whole one
		return nil
	}
	margin := float64(b.GrossCents) / float64(b.SalesCents)
	need := roundUp(float64(b.OperatingCents), margin)
	if b.SalesCents >= need {
		return nil
	}
	short := b.OperatingCents - b.GrossCents
	month := b.Month.Format("January 2006")
	return []Item{{Kind: "break-even", Period: b.Month.Format("2006-01"), Group: GroupProfit, Urgency: Now,
		Title: "Sales in " + month + " didn't cover your expenses",
		Do:    fmt.Sprintf("Aim for sales of about %s on each day you open, or bring the largest expense down.", f.Money(roundUp(float64(need), float64(b.DaysWithSales)))),
		Why: fmt.Sprintf("You kept %s of each sale after the cost of the goods. At that rate, expenses of %s need sales of %s in a month. You had %s.",
			percent(margin*100), f.Money(b.OperatingCents), f.Money(need), f.Money(b.SalesCents)),
		Figures: []Figure{{"Sales in " + month, f.Money(b.SalesCents)}, {"Gross profit", f.Money(b.GrossCents)},
			{"Expenses in your books", f.Money(b.OperatingCents)}, {"Sales needed to break even", f.Money(need)}, {"Days with sales", fmt.Sprint(b.DaysWithSales)}},
		Benefit: f.Money(short) + " short in " + month, BenefitCents: short,
		Basis:  "Expenses posted in your books, less gross profit from recorded sales. The daily figure divides by the days that had sales.",
		Limits: "It is only as complete as your books: a bill or a pay run that isn't posted is missing. Every expense is treated as the same each month. Income tax and money you take out for yourself aren't counted.",
		URL:    "/executive", Link: "Open the report"}}
}

func expensesRose(f *Facts) []Item {
	if f.Books == nil {
		return nil
	}
	var out []Item
	for _, a := range f.Books.Accounts {
		rise := a.Cents - a.AvgCents
		if a.Months < 2 || a.AvgCents <= 0 || rise < f.small(5000) || float64(rise) < 0.2*float64(a.AvgCents) {
			continue
		}
		month := f.Books.Month.Format("January")
		before := fmt.Sprintf("Average of the %d months before with a bill", a.Months)
		out = append(out, Item{Kind: "expense-rose", Ref: a.ID, Period: f.Books.Month.Format("2006-01"), Group: GroupMoney, Urgency: Soon,
			Title:   a.Name + " cost more than usual in " + month,
			Do:      "Open the bills behind it. Ask whether it is one-time, a price rise, or something you no longer need.",
			Why:     fmt.Sprintf("It came to %s. In the three months before, the %d that had a bill averaged %s.", f.Money(a.Cents), a.Months, f.Money(a.AvgCents)),
			Figures: []Figure{{month, f.Money(a.Cents)}, {before, f.Money(a.AvgCents)}},
			Benefit: "up to " + f.Money(rise) + " a month", BenefitCents: rise,
			Basis:  "The month less the earlier average, if the rise repeats.",
			Limits: "A bill paid once a year, or two bills posted in one month, looks like a rise. This doesn't say the expense is unnecessary.",
			URL:    "/ledger", Link: "Open the ledger"})
	}
	return out
}

// quietHours finds the hour of the day that earned least for each hour
// staff worked. It needs clocked hours; without them it says nothing.
func quietHours(f *Facts) []Item {
	type hour struct {
		Hour
		each float64 // gross profit for one staff hour, cents
	}
	var hs []hour
	var gross, minutes int64
	for _, h := range f.Hours {
		if h.StaffMinutes < 60*5 || h.Days < 5 {
			continue
		}
		if !h.CostKnown {
			return nil // comparing hours needs every cost
		}
		g := h.NetCents - h.CostCents
		gross, minutes = gross+g, minutes+h.StaffMinutes
		hs = append(hs, hour{h, float64(g) / (float64(h.StaffMinutes) / 60)})
	}
	if len(hs) < 4 || gross <= 0 {
		return nil
	}
	usual := float64(gross) / (float64(minutes) / 60)
	sort.Slice(hs, func(i, j int) bool {
		if hs[i].each != hs[j].each {
			return hs[i].each < hs[j].each
		}
		return hs[i].Hour.Hour < hs[j].Hour.Hour
	})
	low, high := hs[0], hs[len(hs)-1]
	if low.each >= usual/3 {
		return nil
	}
	clock := func(h int) string {
		at := func(h int) string { return time.Date(2000, 1, 1, h%24, 0, 0, 0, time.UTC).Format("3 PM") }
		return at(h) + " to " + at(h+1)
	}
	return []Item{{Kind: "quiet-hour", Ref: low.Hour.Hour, Group: GroupProfit, Urgency: Plan,
		Title: clock(low.Hour.Hour) + " earns the least for the hours worked",
		Do:    fmt.Sprintf("Compare %s with what an hour of staff costs you. Fewer people then, or more at %s, may pay better.", f.Money(int64(low.each)), clock(high.Hour.Hour)),
		Why: fmt.Sprintf("In that hour, each hour of staff time brought in %s of gross profit. Your usual is %s, and your best hour, %s, brings in %s.",
			f.Money(int64(low.each)), f.Money(int64(usual)), clock(high.Hour.Hour), f.Money(int64(high.each))),
		Figures: []Figure{f.period(), {"Sales in that hour", fmt.Sprint(low.Orders)}, {"Staff time in that hour", fmt.Sprintf("%.1f hours", float64(low.StaffMinutes)/60)}},
		Limits:  "Only sales rung up at the time and hours clocked in AumKeeper count. A shift of more than 16 hours is left out as a forgotten clock-out. Opening, cleaning, cooking and receiving are work that brings in no sale. No saving is estimated because it depends on your wages and rules.",
		URL:     "/schedule", Link: "Open the schedule"}}
}

func wasted(f *Facts) []Item {
	ws := append([]Waste(nil), f.Waste...)
	sort.Slice(ws, func(i, j int) bool {
		if ws[i].CostCents != ws[j].CostCents {
			return ws[i].CostCents > ws[j].CostCents
		}
		return ws[i].ProductID < ws[j].ProductID
	})
	var out []Item
	for _, w := range ws {
		if !w.CostKnown || w.CostCents < f.small(minValueCents) {
			continue
		}
		out = append(out, Item{Kind: "waste", Ref: w.ProductID, Group: GroupStock, Urgency: Soon,
			Title:   fmt.Sprintf("%s of %s were damaged, expired or lost", units(w.Units), w.Name),
			Do:      "Order less at a time, put the oldest in front, or mark it down before it expires.",
			Why:     fmt.Sprintf("Stock recorded as damaged, expired or lost cost you %s in the last four weeks.", f.Money(w.CostCents)),
			Figures: []Figure{f.period(), {"Recorded as waste", units(w.Units)}, {"What it cost", f.Money(w.CostCents)}},
			Benefit: "up to " + f.Money(w.CostCents) + " every four weeks", BenefitCents: w.CostCents,
			Basis:  "What they cost, if none of it happened again.",
			Limits: "Recorded waste goes up when people start writing it down, which is good. Some waste can't be avoided.",
			URL:    productURL(w.ProductID), Link: "Open the product"})
	}
	return out
}

func overdue(f *Facts) []Item {
	ds := append([]Debtor(nil), f.Debtors...)
	sort.Slice(ds, func(i, j int) bool {
		if ds[i].OverdueCents != ds[j].OverdueCents {
			return ds[i].OverdueCents > ds[j].OverdueCents
		}
		return ds[i].ID < ds[j].ID
	})
	var out []Item
	for _, d := range ds {
		if d.OverdueCents < f.small(minValueCents) {
			break
		}
		inv := "1 invoice"
		if d.Invoices != 1 {
			inv = fmt.Sprintf("%d invoices", d.Invoices)
		}
		out = append(out, Item{Kind: "overdue", Ref: d.ID, Group: GroupMoney, Urgency: Now,
			Title:   d.Name + " owes you " + f.Money(d.OverdueCents) + ", past due",
			Do:      "Call or send a reminder, and agree on a date.",
			Why:     fmt.Sprintf("%s past due, the oldest by %s.", inv, days(d.OldestDays)),
			Figures: []Figure{{"Past due", f.Money(d.OverdueCents)}, {"Invoices", inv}, {"Oldest", days(d.OldestDays) + " late"}},
			Benefit: f.Money(d.OverdueCents) + " in cash, once", BenefitCents: d.OverdueCents,
			Basis:  "The unpaid balance of invoices past their due date.",
			Limits: "A payment you received but haven't recorded still shows as owed.",
			URL:    "/invoices", Link: "Open invoices"})
	}
	return out
}

func lateOrders(f *Facts) []Item {
	var out []Item
	for _, o := range f.LateOrders {
		if o.DaysLate < 1 {
			continue
		}
		out = append(out, Item{Kind: "late-order", Ref: o.ID, Group: GroupBuying, Urgency: Soon, Size: int64(o.DaysLate),
			Title:   fmt.Sprintf("Order %d from %s is %s late", o.Number, o.Supplier, days(o.DaysLate)),
			Do:      "Ask the supplier for a date. If it arrived, record it so that your stock is right.",
			Why:     fmt.Sprintf("%s worth %s haven't been recorded as received.", units(o.Units), f.Money(o.CostCents)),
			Figures: []Figure{{"Still to come", units(o.Units)}, {"At the ordered cost", f.Money(o.CostCents)}},
			Limits:  "No benefit is estimated. The date is the one typed on the order.",
			URL:     fmt.Sprintf("/purchasing/orders/%d", o.ID), Link: "Open the order"})
	}
	return out
}
