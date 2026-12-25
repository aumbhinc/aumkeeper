package posreport

import (
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ThinMarginBP is the gross margin, in hundredths of a percent, under which
// a product that still earns something counts as a thin margin: under 10%.
const ThinMarginBP = 1000

// MaxSuggestions is how many suggestions "What to do first" holds.
const MaxSuggestions = 5

// maxStockHintDays is the longest report whose stock differences become a
// suggestion. Over more days deliveries explain most of them.
const maxStockHintDays = 7

// StockState is what AumKeeper knows about a product's stock.
type StockState int

const (
	StockNotTracked StockState = iota
	StockNeverCounted
	StockCounted
)

// ItemCode is a code that scans to a product or to one of its packs.
type ItemCode struct {
	Value string
	Units int64 // single units one sale of it takes: 1, or a pack's size
	SKU   bool  // a SKU rather than a barcode
}

// Item is one product of the business's catalog.
type Item struct {
	ID       int
	Name     string
	Archived bool
	Codes    []ItemCode // SKUs and barcodes, the packs' too
	// CostCents and PriceCents are for one single unit. nil is unknown.
	CostCents  *int64
	PriceCents *int64
	Stock      StockState
	OnHand     int64 // single units, when Stock is StockCounted
}

// Expense is one category's total for the report's days.
type Expense struct {
	Category string
	Cents    int64
}

// Input is a report and what AumKeeper knows about the business. Every
// amount is in the report's own unit: see MinorUnits.
type Input struct {
	Report Report
	Items  []Item
	// Expenses recorded in AumKeeper for From to To, by category. nil means
	// they could not be read; empty means none were recorded.
	Expenses []Expense
}

// MinorUnits turns an amount such as 12.5 into the whole units a Report
// counts in: hundredths for two decimals, whole rupees or yen for none.
func MinorUnits(amount float64, exponent int) int64 {
	return int64(math.Round(amount * math.Pow10(exponent)))
}

// Match says how a row was tied to a product in the catalog.
type Match int

const (
	Unmatched Match = iota
	ByBarcode
	BySKU
	ByName
)

// Product is everything the report says about one product.
type Product struct {
	ItemID int // 0 when it isn't in the catalog
	Name   string
	Code   string
	Match  Match
	// QtyMilli is in thousandths of a single unit: a case of 24 sold once
	// is 24000. 0 when the report has no quantities.
	QtyMilli  int64
	NetCents  int64
	CostCents int64 // of the rows whose cost is known
	// CostKnown: every row's cost is known, so profit can be worked out.
	CostKnown bool
	// TodaysCost: some of the cost is the catalog's cost of today.
	TodaysCost bool
	// PriceCents is the catalog's price of one unit, nil when unknown.
	PriceCents *int64
	// OnHand is the catalog's count, for a stock difference.
	OnHand int64
}

// ProfitCents is sales less cost. ok is false when a cost is missing.
func (p Product) ProfitCents() (cents int64, ok bool) {
	return p.NetCents - p.CostCents, p.CostKnown
}

// MarginBP is the gross margin in hundredths of a percent, rounded down.
func (p Product) MarginBP() (bp int64, ok bool) {
	if !p.CostKnown || p.NetCents <= 0 {
		return 0, false
	}
	return mulDiv(p.NetCents-p.CostCents, 10_000, p.NetCents)
}

// PerUnit spreads cents over the units sold. ok is false with no quantity.
func (p Product) PerUnit(cents int64) (int64, bool) {
	if p.QtyMilli <= 0 {
		return 0, false
	}
	return mulDiv(cents, 1000, p.QtyMilli)
}

// Amount is the sales of one category or day.
type Amount struct {
	Label string    // a category; "" for rows without one
	Day   time.Time // a day; zero for rows without one
	Cents int64
}

// NetHeld is why no net profit is given.
type NetHeld string

const (
	NetShown         NetHeld = ""
	HeldNoSales      NetHeld = "no sales"
	HeldTax          NetHeld = "sales include tax"
	HeldCosts        NetHeld = "costs missing"
	HeldPeriod       NetHeld = "days unknown"
	HeldUnsure       NetHeld = "file unclear"
	HeldNotRead      NetHeld = "expenses not read"
	HeldNoneRecorded NetHeld = "no expenses recorded"
)

// Action is the kind of a suggestion.
type Action string

const (
	ActLoss     Action = "loses money"
	ActThin     Action = "thin margin"
	ActCost     Action = "add costs"
	ActAdd      Action = "add products"
	ActStock    Action = "count stock"
	ActTotal    Action = "check total"
	ActItems    Action = "ask for products"
	ActExpenses Action = "record expenses"
)

// Suggestion is one thing the owner may want to do. The caller words it.
type Suggestion struct {
	Action Action
	// Cents is the money involved: the sales of the products it is about,
	// so that suggestions can be compared. For ActStock it is the sales of
	// the units over the count, and for ActTotal the difference.
	Cents int64
	// Product is the one it is about, or the largest of Count.
	Product Product
	Count   int
	// Link is the page where the owner would do it.
	Link string
}

// Result is what a report means.
type Result struct {
	Kind     Kind
	From, To time.Time
	// PeriodKnown: the report's first and last day are certain.
	PeriodKnown bool

	Rows        int
	SalesCents  int64 // after discounts and refunds, before tax
	RefundCents int64 // what was given back, above zero
	RefundRows  int
	// SalesIncludeTax: the sales hold tax, so no profit is given from them.
	SalesIncludeTax bool
	// BeforeDiscounts and TaxUnclear are the report's own.
	BeforeDiscounts, TaxUnclear bool

	// Costs. CoveredCents is the sales of the rows whose cost is known.
	CoveredCents int64
	CostCents    int64
	CostRows     int
	// CostComplete: every row's cost is known.
	CostComplete bool
	// CoverageBP is the share of sales with a known cost, in hundredths of
	// a percent and rounded down; under 10000 unless CostComplete. Refunds
	// never lift it.
	CoverageBP int64
	// TodaysCostRows is how many rows use the catalog's cost of today.
	TodaysCostRows int
	// NoQuantityRows is how many rows have a product whose cost AumKeeper
	// knows, but no quantity to multiply it by.
	NoQuantityRows int

	// Gross profit and margin, only over CoveredCents.
	GrossCents int64
	GrossKnown bool
	MarginBP   int64
	MarginOK   bool

	// Expenses for the report's days, without what was paid for stock:
	// the cost of the goods sold is already taken off the gross profit.
	Expenses       []Expense
	ExpenseCents   int64
	StockPurchases []Expense
	// NetCents is an estimate: gross profit less the recorded expenses.
	NetCents int64
	Held     NetHeld

	CatalogEmpty bool
	Matched      map[Match]int // products by how they were matched

	Products     []Product // every product, most sales first
	Losing       []Product // cost more than they brought in, largest loss first
	Thin         []Product // earn under ThinMarginBP, most sales first
	NoCost       []Product // in the catalog, without a cost
	NotInCatalog []Product // sold by the register, not in the catalog
	StockHints   []Product // counted, and sold more than the count
	Categories   []Amount
	Days         []Amount

	// StatedCents is the report's own total; Difference is that less the rows.
	StatedCents     *int64
	DifferenceCents int64

	Suggestions []Suggestion
}

// Analyze works out what a report means. It only computes: it reads no
// database, keeps nothing and changes nothing.
func Analyze(in Input) Result {
	rep := in.Report
	r := Result{
		Kind: rep.Kind, From: rep.From, To: rep.To,
		SalesIncludeTax: rep.NetIncludesTax, CatalogEmpty: len(in.Items) == 0,
		BeforeDiscounts: rep.BeforeDiscounts, TaxUnclear: rep.TaxUnclear,
		Matched: map[Match]int{},
	}
	cat := newCatalog(in.Items)
	products := map[string]*Product{}
	todays := map[*Product]*big.Int{} // in thousandths of a cent
	var order []*Product
	categories, days := map[string]*Amount{}, map[time.Time]*Amount{}
	var dated, undated, missing int
	var covered, all big.Int

	for _, l := range rep.Lines {
		rows := max(1, l.Rows)
		r.Rows += rows
		r.SalesCents += l.NetCents
		if l.NetCents < 0 {
			r.RefundCents -= l.NetCents
			r.RefundRows += rows
		}
		if l.Date.IsZero() {
			undated++
		} else {
			dated++
		}
		addAmount(categories, strings.ToLower(clean(l.Category)), Amount{Label: clean(l.Category)}, l.NetCents)
		day := l.Date
		if !day.IsZero() {
			day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
		}
		addAmount(days, day, Amount{Day: day}, l.NetCents)

		item, units, how := cat.match(l)
		qty, fits := mulDiv(l.QtyMilli, units, 1)
		if !fits {
			qty = 0
		}
		cost, known, today := lineCost(l, item, qty)
		// A row of nothing has no cost to miss.
		empty := l.NetCents == 0 && l.QtyMilli == 0 && !known
		all.Add(&all, big.NewInt(magnitude(l.NetCents)))
		switch {
		case known:
			r.CoveredCents += l.NetCents
			if !today {
				r.CostCents += cost
			}
			r.CostRows += rows
			covered.Add(&covered, big.NewInt(magnitude(l.NetCents)))
			if today {
				r.TodaysCostRows += rows
			}
		case !empty:
			missing++
			if item != nil && item.CostCents != nil && qty == 0 {
				r.NoQuantityRows += rows
			}
		}

		code, name := strings.TrimSpace(l.Code), clean(l.Name)
		if item == nil && code == "" && name == "" {
			continue // a day's or a department's total, not a product
		}
		key := "code " + strings.ToUpper(code)
		switch {
		case item != nil:
			key = "item " + strconv.Itoa(item.ID)
		case code == "":
			key = "name " + strings.ToLower(name)
		}
		p := products[key]
		if p == nil {
			p = &Product{Name: name, Code: code, Match: how, CostKnown: true}
			if name == "" {
				p.Name = code
			}
			if item != nil {
				p.ItemID, p.Name, p.PriceCents = item.ID, item.Name, item.PriceCents
				p.OnHand = item.OnHand
			}
			products[key] = p
			order = append(order, p)
			r.Matched[how]++
		}
		p.QtyMilli += qty
		p.NetCents += l.NetCents
		if today {
			if p.TodaysCost = true; todays[p] == nil {
				todays[p] = new(big.Int)
			}
			todays[p].Add(todays[p], big.NewInt(cost))
		} else if known {
			p.CostCents += cost
		} else if !empty {
			p.CostKnown = false
		}
	}

	// Rounded once for each product, and up: rounding each row of a weighed
	// product would give another cost for the same sales summed by day.
	for p, thousandths := range todays {
		up := thousandths.Div(thousandths.Neg(thousandths), big.NewInt(1000))
		cents := -up.Int64()
		p.CostCents += cents
		r.CostCents += cents
	}

	r.CostComplete = r.CostRows > 0 && missing == 0
	r.CoverageBP = share(&covered, &all, r.CostComplete)
	if r.SalesCents > 0 && r.CoveredCents >= 0 && !r.CostComplete {
		// The plain share, which the owner can check, unless refunds without
		// a cost make it the larger of the two.
		if bp, ok := mulDiv(r.CoveredCents, 10_000, r.SalesCents); ok {
			r.CoverageBP = min(r.CoverageBP, bp)
		}
	}
	if r.CostRows > 0 && !r.SalesIncludeTax {
		r.GrossCents, r.GrossKnown = r.CoveredCents-r.CostCents, true
		if r.CoveredCents > 0 {
			r.MarginBP, r.MarginOK = mulDiv(r.GrossCents, 10_000, r.CoveredCents)
		}
	}
	// With days on some rows only, the others may be from any day, and the
	// expenses of the known days would be too few.
	r.PeriodKnown = !rep.From.IsZero() && !rep.To.IsZero() && !rep.To.Before(rep.From) && (dated == 0 || undated == 0)
	// Rows that come to more than the report's own total may hold sales that
	// weren't, or discounts that weren't taken off.
	r.expenses(in.Expenses, rep.Unsure || rep.StatedNetCents != nil && *rep.StatedNetCents < r.SalesCents)

	for _, p := range order {
		r.place(*p, cat.items[p.ItemID])
	}
	bySales := func(ps []Product) {
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].NetCents > ps[j].NetCents })
	}
	for _, ps := range [][]Product{r.Products, r.Thin, r.NoCost, r.NotInCatalog, r.StockHints} {
		bySales(ps)
	}
	sort.SliceStable(r.Losing, func(i, j int) bool {
		return r.Losing[i].NetCents-r.Losing[i].CostCents < r.Losing[j].NetCents-r.Losing[j].CostCents
	})
	r.Categories = amounts(categories, func(a Amount) bool { return a.Label != "" })
	sort.SliceStable(r.Categories, func(i, j int) bool { return r.Categories[i].Cents > r.Categories[j].Cents })
	r.Days = amounts(days, func(a Amount) bool { return !a.Day.IsZero() })
	sort.SliceStable(r.Days, func(i, j int) bool { return r.Days[i].Day.Before(r.Days[j].Day) })

	if rep.StatedNetCents != nil {
		stated := *rep.StatedNetCents
		r.StatedCents, r.DifferenceCents = &stated, stated-r.SalesCents
	}
	r.suggest()
	return r
}

// place puts a product on the lists it belongs to.
func (r *Result) place(p Product, item *Item) {
	r.Products = append(r.Products, p)
	profit, known := p.ProfitCents()
	sold := p.QtyMilli > 0 || (p.QtyMilli == 0 && p.NetCents > 0)
	switch margin, ok := p.MarginBP(); {
	case known && sold && p.NetCents >= 0 && profit < 0:
		// True with tax in the sales too: without it the loss is larger.
		r.Losing = append(r.Losing, p)
	case ok && sold && margin < ThinMarginBP && !r.SalesIncludeTax:
		r.Thin = append(r.Thin, p)
	}
	if item == nil {
		r.NotInCatalog = append(r.NotInCatalog, p)
		return
	}
	if !p.CostKnown && (item.CostCents == nil || *item.CostCents <= 0) {
		r.NoCost = append(r.NoCost, p)
	}
	if item.Stock == StockCounted && p.QtyMilli > max(0, item.OnHand)*1000 {
		r.StockHints = append(r.StockHints, p)
	}
}

// expenses fills in the recorded expenses and, only when nothing it needs is
// missing, the estimated net profit. Each reason to hold it back is a case
// where the figure would look better than the business did.
func (r *Result) expenses(recorded []Expense, unsure bool) {
	if r.PeriodKnown {
		for _, e := range recorded {
			if isStockPurchase(e.Category) {
				r.StockPurchases = append(r.StockPurchases, e)
				continue
			}
			r.Expenses = append(r.Expenses, e)
			r.ExpenseCents += e.Cents
		}
	}
	switch {
	case r.Rows == 0:
		r.Held = HeldNoSales
	case r.SalesIncludeTax:
		r.Held = HeldTax
	case !r.CostComplete:
		r.Held = HeldCosts
	case unsure:
		r.Held = HeldUnsure
	case !r.PeriodKnown:
		r.Held = HeldPeriod
	case recorded == nil:
		r.Held = HeldNotRead
	case len(r.Expenses) == 0:
		r.Held = HeldNoneRecorded
	default:
		r.NetCents = r.GrossCents - r.ExpenseCents
	}
}

// stockPurchases are categories that mean goods bought to sell again.
var stockPurchases = []string{
	"stock", "stock purchase", "stock purchases", "stock bought", "cogs", "goods", "goods for resale",
	"goods for sale", "merchandise", "purchases", "product purchases", "products", "supplier purchases", "wholesale purchases",
}

// isStockPurchase reports whether an expense category is stock that was
// bought. The owner types categories, so the page shows what was left out.
func isStockPurchase(category string) bool {
	c := strings.ToLower(clean(category))
	return strings.Contains(c, "inventory") || strings.Contains(c, "cost of goods") || slices.Contains(stockPurchases, c)
}

// suggest picks at most MaxSuggestions. The two largest losses always get a
// place, the rest go to the most money, and all are listed by money.
func (r *Result) suggest() {
	page := func(p Product) string {
		if p.ItemID == 0 {
			return "/tools/profit-margin-calculator"
		}
		return "/products/" + strconv.Itoa(p.ItemID) + "#pricing"
	}
	var first, rest []Suggestion
	for i, p := range r.Losing {
		if i < 2 {
			first = append(first, Suggestion{Action: ActLoss, Cents: p.NetCents, Product: p, Count: 1, Link: page(p)})
		}
	}
	for i, p := range r.Thin {
		if i < 2 {
			rest = append(rest, Suggestion{Action: ActThin, Cents: p.NetCents, Product: p, Count: 1, Link: page(p)})
		}
	}
	group := func(a Action, ps []Product, link string) {
		var cents int64
		for _, p := range ps {
			cents += max(0, p.NetCents)
		}
		if len(ps) > 0 {
			rest = append(rest, Suggestion{Action: a, Cents: cents, Product: ps[0], Count: len(ps), Link: link})
		}
	}
	if len(r.NoCost) > 0 {
		group(ActCost, r.NoCost, "/products/"+strconv.Itoa(r.NoCost[0].ItemID)+"#cost")
	}
	// Products the register sold with a cost of its own need no adding to
	// know their profit.
	toAdd := slices.DeleteFunc(slices.Clone(r.NotInCatalog), func(p Product) bool { return p.CostKnown })
	if len(toAdd) == 1 {
		group(ActAdd, toAdd, "/addproduct")
	} else {
		group(ActAdd, toAdd, "/products/import")
	}
	if r.PeriodKnown && r.To.Sub(r.From) < maxStockHintDays*24*time.Hour {
		group(ActStock, r.StockHints, "/products/counts")
		if n := len(rest); len(r.StockHints) > 0 {
			// Only the units over the count are in question.
			rest[n-1].Cents = 0
			for _, p := range r.StockHints {
				if over, ok := mulDiv(max(0, p.NetCents), p.QtyMilli-max(0, p.OnHand)*1000, p.QtyMilli); ok {
					rest[n-1].Cents += over
				}
			}
		}
	}
	if r.DifferenceCents != 0 {
		rest = append(rest, Suggestion{Action: ActTotal, Cents: magnitude(r.DifferenceCents), Link: "/register-report"})
	}
	if r.Rows > 0 && len(r.Products) == 0 {
		rest = append(rest, Suggestion{Action: ActItems, Cents: r.SalesCents, Link: "/register-report"})
	}
	if r.Held == HeldNoneRecorded {
		// How much is missing isn't known, so no money is claimed for it.
		rest = append(rest, Suggestion{Action: ActExpenses, Link: "/ledger"})
	}
	byMoney := func(s []Suggestion) {
		sort.SliceStable(s, func(i, j int) bool { return s[i].Cents > s[j].Cents })
	}
	byMoney(rest)
	all := append(first, rest...)
	r.Suggestions = all[:min(len(all), MaxSuggestions)]
	byMoney(r.Suggestions)
}

// lineCost is what a row's goods cost: the report's own cost, or else the
// catalog's cost of today. A cost of 0 on something sold is a register
// without costs, not free goods, so it is unknown, as everywhere else in
// AumKeeper. Today's cost is in thousandths of a cent, not rounded yet.
func lineCost(l Line, item *Item, units int64) (cost int64, known, today bool) {
	if c, ok := ownCost(l); ok {
		return c, true, false
	}
	if item == nil || item.CostCents == nil || *item.CostCents <= 0 || units == 0 {
		return 0, false, false
	}
	c, ok := mulDiv(*item.CostCents, units, 1)
	return c, ok, ok
}

// ownCost is the cost the report itself gives a row: above zero for a sale
// and below for a refund, never 0.
func ownCost(l Line) (cents int64, known bool) {
	if l.CostCents == nil || *l.CostCents == 0 {
		return 0, false
	}
	sign := l.QtyMilli
	if sign == 0 {
		sign = l.NetCents
	}
	switch c := *l.CostCents; {
	case sign < 0:
		return -magnitude(c), true // some registers print a refund's cost without its minus sign
	case c > 0:
		return c, true
	}
	return 0, false
}

// catalog finds products by what a report prints.
type catalog struct {
	items    map[int]*Item
	barcodes map[string][]codeRef // as written
	zeros    map[string][]codeRef // without leading zeros
	noCheck  map[string][]codeRef // without leading zeros and check digit
	skus     map[string][]codeRef
	names    map[string][]codeRef
}

type codeRef struct {
	item  int
	units int64
}

func newCatalog(items []Item) catalog {
	c := catalog{items: map[int]*Item{}, barcodes: map[string][]codeRef{}, zeros: map[string][]codeRef{},
		noCheck: map[string][]codeRef{}, skus: map[string][]codeRef{}, names: map[string][]codeRef{}}
	add := func(m map[string][]codeRef, key string, ref codeRef) {
		if key != "" && !slices.Contains(m[key], ref) {
			m[key] = append(m[key], ref)
		}
	}
	archived := map[string][]codeRef{}
	for i := range items {
		it := &items[i]
		c.items[it.ID] = it
		for _, code := range it.Codes {
			ref := codeRef{it.ID, max(1, code.Units)}
			if code.SKU {
				add(c.skus, strings.ToUpper(strings.TrimSpace(code.Value)), ref)
				continue
			}
			add(c.barcodes, strings.TrimSpace(code.Value), ref)
			if d := digits(code.Value); d != "" {
				add(c.zeros, d, ref)
				if hasCheckDigit(d) {
					add(c.noCheck, d[:len(d)-1], ref)
				}
			}
		}
		names := c.names
		if it.Archived {
			names = archived
		}
		add(names, strings.ToLower(clean(it.Name)), codeRef{it.ID, 1})
	}
	// An archived product answers to its name only when no other does.
	for name, refs := range archived {
		if len(c.names[name]) == 0 {
			c.names[name] = refs
		}
	}
	return c
}

// match finds a row's product by barcode, then SKU, then name. More than one
// that fits is no match: nothing is guessed.
func (c catalog) match(l Line) (*Item, int64, Match) {
	found := func(refs []codeRef, how Match) (*Item, int64, Match) {
		if len(refs) != 1 {
			return nil, 1, Unmatched
		}
		return c.items[refs[0].item], refs[0].units, how
	}
	code := strings.TrimSpace(l.Code)
	// A short number is often the register's own count of its products: its
	// 12 and AumKeeper's 12 may be two things, so the names have to agree.
	// A product of exactly that name comes first.
	short := code != "" && len(code) < 8 && strings.Trim(code, "0123456789") == ""
	d := digits(code)
	named, units, byName := found(c.names[strings.ToLower(clean(l.Name))], ByName)
	for _, try := range []struct {
		refs    []codeRef
		how     Match
		certain bool
	}{
		{c.barcodes[code], ByBarcode, !short},
		{c.nearBarcodes(d), ByBarcode, len(d) >= 10},
		{c.skus[strings.ToUpper(code)], BySKU, !short},
	} {
		if code == "" {
			break
		}
		if it, n, how := found(try.refs, try.how); it != nil && (try.certain || alike(l.Name, it.Name) && (named == nil || named == it)) {
			return it, n, how
		}
	}
	if named != nil && len(d) >= 10 && slices.ContainsFunc(named.Codes, func(c ItemCode) bool { return !c.SKU && len(digits(c.Value)) >= 10 }) {
		return nil, 1, Unmatched // the same name in another size
	}
	return named, units, byName
}

// sizeWords are on too many products to say that two are the same.
var sizeWords = set("pack packs can cans bottle bottles case box bag the and with for size small medium large regular each single")

// alike says that two names have a word in common, or that one has none.
func alike(a, b string) bool {
	split := func(s string) []string {
		words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) })
		return slices.DeleteFunc(words, func(w string) bool { return len(w) < 3 || sizeWords[w] })
	}
	first, second := split(a), split(b)
	if len(first) == 0 || len(second) == 0 {
		return true
	}
	for _, x := range first {
		for _, y := range second {
			if strings.HasPrefix(x, y) || strings.HasPrefix(y, x) {
				return true
			}
		}
	}
	return false
}

// nearBarcodes are the products whose barcode is d but for leading zeros,
// which spreadsheets drop and which set a UPC-A apart from its EAN-13, or
// but for the check digit, which some registers leave out. A full barcode is
// never taken for one without its check digit.
func (c catalog) nearBarcodes(d string) []codeRef {
	if d == "" {
		return nil
	}
	refs := slices.Clone(c.zeros[d])
	join := func(more []codeRef) {
		for _, ref := range more {
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	whole := func(d string) bool { return len(d) >= 12 && hasCheckDigit(d) }
	if !whole(d) {
		join(c.noCheck[d])
	}
	if hasCheckDigit(d) && !whole(d[:len(d)-1]) {
		join(c.zeros[d[:len(d)-1]])
	}
	return refs
}

// digits is a numeric barcode without spaces, dashes and leading zeros, or
// "" when code isn't one. Short numbers are left out, so that product
// number 12 never means 012.
func digits(code string) string {
	code = strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code))
	if len(code) > 14 || strings.Trim(code, "0123456789") != "" {
		return ""
	}
	if code = strings.TrimLeft(code, "0"); len(code) < 7 {
		return ""
	}
	return code
}

// hasCheckDigit reports whether the last digit is the check digit of a UPC,
// EAN or GTIN barcode.
func hasCheckDigit(d string) bool {
	if len(d) < 8 {
		return false
	}
	sum := 0
	for i := range len(d) {
		n := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			n *= 3
		}
		sum += n
	}
	return sum%10 == 0
}

// clean trims text and joins runs of spaces.
func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// magnitude is n without its sign.
func magnitude(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// mulDiv is a*b/c rounded down, exact on the way. ok is false when it
// doesn't fit.
func mulDiv(a, b, c int64) (n int64, ok bool) {
	x := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	x.Div(x, big.NewInt(c)) // rounds down for c > 0
	return x.Int64(), x.IsInt64()
}

// share is part of all in hundredths of a percent, rounded down, and only
// 100% when nothing is missing.
func share(part, all *big.Int, complete bool) int64 {
	if complete {
		return 10_000
	}
	if all.Sign() == 0 {
		return 0
	}
	x := new(big.Int).Mul(part, big.NewInt(10_000))
	return min(9_999, x.Div(x, all).Int64())
}

func addAmount[K comparable](m map[K]*Amount, key K, a Amount, cents int64) {
	if m[key] == nil {
		m[key] = &a
	}
	m[key].Cents += cents
}

// amounts lists m when at least one entry has a real label.
func amounts[K comparable](m map[K]*Amount, real func(Amount) bool) []Amount {
	var out []Amount
	labelled := false
	for _, a := range m {
		out = append(out, *a)
		labelled = labelled || real(*a)
	}
	if !labelled {
		return nil
	}
	// Maps have no order; give ties one.
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}
