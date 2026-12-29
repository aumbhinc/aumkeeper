package domain

import (
	"cmp"
	"math"
	"math/big"
	"slices"
	"strconv"

	"aumkeeper/internal/currency"
)

// This file is how a sale is taxed when its products are taxed differently
// (#1536). The rule: the lines that share a rate are a sale of their own.
// The order discount is shared among those groups in proportion, and each
// group is then taxed, stored and refunded exactly as a sale with one rate
// always was. A sale whose lines all share a rate is one group, so its
// amounts are the same to the cent as before categories existed.

// How a line is taxed. Zero-rated and exempt sales both charge no tax, but
// tax offices count them apart.
const (
	TaxTaxable   = "taxable"
	TaxZeroRated = "zero_rated"
	TaxExempt    = "exempt"
)

// TaxKinds are the kinds in the order they are listed.
var TaxKinds = []string{TaxTaxable, TaxZeroRated, TaxExempt}

// LineTax is how one product or line is taxed. Category is the owner's name
// for it, "" for the business's standard rate. Rate is in percent and is 0
// unless Kind is TaxTaxable. A taxable line at 0 had no tax charged: the
// business has no rate, or the whole sale was made without tax.
type LineTax struct {
	Category string
	Kind     string
	Rate     float64
}

// milli is the rate in thousandths of a percent, as it is stored.
func (l LineTax) milli() int64 { return int64(math.Round(l.Rate * 1000)) }

// Code names the kind and rate briefly ("taxable:13"), to tell whether a
// line is still taxed as it was when a price was quoted.
func (l LineTax) Code() string { return l.Kind + ":" + strconv.FormatFloat(l.Rate, 'f', -1, 64) }

// compareTax puts the highest rate first, then zero-rated, then exempt. The
// order is fixed, not the order things were rung up in, so the same basket
// always comes to the same total.
func compareTax(a, b LineTax) int {
	if c := cmp.Compare(b.milli(), a.milli()); c != 0 {
		return c
	}
	return cmp.Compare(slices.Index(TaxKinds, a.Kind), slices.Index(TaxKinds, b.Kind))
}

// For is how a line with category l is taxed under t: l's own way, or the
// business's standard rate for nil.
func (t SaleTax) For(l *LineTax) LineTax {
	if l == nil {
		return LineTax{Kind: TaxTaxable, Rate: t.Rate}
	}
	if l.Kind != TaxTaxable {
		return LineTax{Category: l.Category, Kind: l.Kind}
	}
	return *l
}

// At is t with l's rate: what a product taxed that way is priced with.
func (t SaleTax) At(l *LineTax) SaleTax {
	t.Rate = t.For(l).Rate
	return t
}

// AllocateCents is the cumulative share numerator/denominator of a
// nonnegative amount, rounded down. Differences of successive shares add
// back up to every cent.
func AllocateCents(amount, numerator, denominator int64) int64 {
	if denominator == 0 {
		return 0
	}
	var result big.Int
	result.Mul(big.NewInt(amount), big.NewInt(numerator))
	return result.Quo(&result, big.NewInt(denominator)).Int64()
}

// TaxedLine is a line's part of the sale's money once the order discount is
// off. Net and TaxCents are what the line adds to net sales and to tax;
// Taxed is false for a line sold before lines kept them.
type TaxedLine struct {
	LineTax
	Total         int64 // unit × quantity less the line's own discount
	Net, TaxCents int64
	Taxed         bool
}

// shareGroup divides a group's net and tax among its lines (indexes into
// lines). Added tax is shared beside the net. Tax inside the prices is found
// inside each line's share of the price, so a line is never less than its
// tax.
func shareGroup(lines []TaxedLine, group []int, net, tax int64, inclusive bool) {
	var subtotal, before int64
	for _, i := range group {
		subtotal += lines[i].Total
	}
	for _, i := range group {
		after := before + lines[i].Total
		l := &lines[i]
		if inclusive {
			base := net + tax
			from, to := AllocateCents(base, before, subtotal), AllocateCents(base, after, subtotal)
			l.TaxCents = AllocateCents(tax, to, base) - AllocateCents(tax, from, base)
			l.Net = to - from - l.TaxCents
		} else {
			l.Net = AllocateCents(net, after, subtotal) - AllocateCents(net, before, subtotal)
			l.TaxCents = AllocateCents(tax, after, subtotal) - AllocateCents(tax, before, subtotal)
		}
		l.Taxed = true
		before = after
	}
}

// taxGroups lists the lines of each kind and rate, highest rate first.
func taxGroups(lines []TaxedLine) [][]int {
	var groups [][]int
	for i := range lines {
		j := slices.IndexFunc(groups, func(g []int) bool { return compareTax(lines[g[0]].LineTax, lines[i].LineTax) == 0 })
		if j < 0 {
			groups = append(groups, []int{i})
			continue
		}
		groups[j] = append(groups[j], i)
	}
	slices.SortFunc(groups, func(a, b []int) int { return compareTax(lines[a[0]].LineTax, lines[b[0]].LineTax) })
	return groups
}

// taxLines works out the tax on a sale of lines that comes to total after
// its discounts, filling in each line's Net and TaxCents. When the whole
// sale has no tax, removed is what was taken out of prices that held some.
func taxLines(lines []TaxedLine, total int64, t SaleTax) (tax, removed int64) {
	var subtotal, before int64
	for _, l := range lines {
		subtotal += l.Total
	}
	for _, group := range taxGroups(lines) {
		after := before
		for _, i := range group {
			after += lines[i].Total
		}
		amount := AllocateCents(total, after, subtotal) - AllocateCents(total, before, subtotal)
		before = after
		on := SaleTax{Rate: lines[group[0]].Rate, Inclusive: t.Inclusive}.On(amount)
		if t.Exempt {
			if t.Inclusive && t.NoTaxReduces {
				removed += on
				amount -= on
			}
			on = 0
		}
		net := amount
		if t.Inclusive {
			net -= on
		}
		shareGroup(lines, group, net, on, t.Inclusive)
		tax += on
	}
	if t.Exempt { // no tax on the whole sale, whatever each product carries
		for i := range lines {
			lines[i].LineTax = LineTax{Kind: TaxTaxable}
		}
	}
	return tax, removed
}

// LineShare is a line's money as a refund divides it: see Units.
type LineShare struct {
	Net, Tax int64
	// Prices that include tax: the line's stretch of its group's money, and
	// the tax inside the group.
	inclusive            bool
	from, base, groupTax int64
}

// Units is the net and tax of units before..after of the line's qty. Any
// run of refunds that returns the whole line adds up to its Net and Tax, and
// when prices include tax the customer gets back exactly their share of the
// price they paid.
func (s LineShare) Units(before, after, qty int64) (net, tax int64) {
	if !s.inclusive {
		return AllocateCents(s.Net, after, qty) - AllocateCents(s.Net, before, qty),
			AllocateCents(s.Tax, after, qty) - AllocateCents(s.Tax, before, qty)
	}
	from, to := s.from+AllocateCents(s.Net+s.Tax, before, qty), s.from+AllocateCents(s.Net+s.Tax, after, qty)
	tax = AllocateCents(s.groupTax, to, s.base) - AllocateCents(s.groupTax, from, s.base)
	return to - from - tax, tax
}

// ShareSale divides a stored sale's net and tax among its lines, in the
// order they were stored. Lines keep what they were sold with; a sale from
// before that is one group at the order's single rate. ok is false when the
// lines don't add up to the sale.
func ShareSale(lines []TaxedLine, net, tax int64, inclusive bool) (shares []LineShare, ok bool) {
	lines = slices.Clone(lines)
	if len(lines) > 0 && !slices.ContainsFunc(lines, func(l TaxedLine) bool { return l.Taxed }) {
		all := make([]int, len(lines))
		for i := range lines {
			all[i], lines[i].LineTax = i, LineTax{Kind: TaxTaxable}
		}
		shareGroup(lines, all, net, tax, inclusive)
	}
	shares = make([]LineShare, len(lines))
	for _, group := range taxGroups(lines) {
		var base, groupTax, from int64
		for _, i := range group {
			base += lines[i].Net + lines[i].TaxCents
			groupTax += lines[i].TaxCents
		}
		for _, i := range group {
			l := lines[i]
			shares[i] = LineShare{Net: l.Net, Tax: l.TaxCents, inclusive: inclusive, from: from, base: base, groupTax: groupTax}
			from += l.Net + l.TaxCents
			net -= l.Net
			tax -= l.TaxCents
			if !l.Taxed {
				return nil, false
			}
		}
	}
	return shares, net == 0 && tax == 0
}

// TaxAmount is the net sales and tax at one rate.
type TaxAmount struct {
	LineTax       // Category is "" when the lines had different ones
	Net, TaxCents int64
}

// SumTax adds amounts up by kind and rate, highest rate first.
func SumTax(amounts []TaxAmount) []TaxAmount {
	var out []TaxAmount
	for _, a := range amounts {
		i := slices.IndexFunc(out, func(o TaxAmount) bool { return compareTax(o.LineTax, a.LineTax) == 0 })
		if i < 0 {
			out = append(out, a)
			continue
		}
		out[i].Net += a.Net
		out[i].TaxCents += a.TaxCents
		if out[i].Category != a.Category {
			out[i].Category = ""
		}
	}
	slices.SortStableFunc(out, func(a, b TaxAmount) int { return compareTax(a.LineTax, b.LineTax) })
	return out
}

// TaxCategory is a way of taxing products that the owner set up, such as a
// reduced rate or exempt goods.
type TaxCategory struct {
	ID     int
	Name   string
	Kind   string
	Rate   float64
	Active bool // false: retired, no longer offered
	// Products is how many products, archived ones aside, are taxed this way.
	Products int
}

// Tax is how a product in the category is taxed.
func (c TaxCategory) Tax() LineTax { return LineTax{Category: c.Name, Kind: c.Kind, Rate: c.Rate} }

// Treatment says what the category does: "5%", "Zero-rated" or "Exempt".
func (l LineTax) Treatment() string {
	switch l.Kind {
	case TaxZeroRated:
		return "Zero-rated"
	case TaxExempt:
		return "Exempt"
	}
	return FormatRate(l.Rate) + "%"
}

// String is the category as the settings' history records it.
func (c TaxCategory) String() string {
	s := c.Name + ": " + c.Tax().Treatment()
	if !c.Active {
		s += ", retired"
	}
	return s
}

// TaxLine is one line about tax on a receipt, invoice or checkout. Base is
// what a rate was charged on, 0 when the document needn't say.
type TaxLine struct {
	Label        string
	Base, Amount float64
}

// BaseCents and AmountCents are for pages that print cents.
func (l TaxLine) BaseCents() int64   { return Cents(l.Base) }
func (l TaxLine) AmountCents() int64 { return Cents(l.Amount) }

// TaxLines is what a document says about a sale's tax, name being what the
// business calls it. added goes above the total, because it is part of the
// sum; notes go below it: tax already inside the prices, and what was sold
// with none. Unless detailed, a sale has at most the one line it always had.
func TaxLines(amounts []TaxAmount, inclusive, detailed bool, name string) (added, notes []TaxLine) {
	inline := currency.InlineTaxName(name)
	for _, a := range amounts {
		if a.Kind == TaxTaxable && a.TaxCents > 0 {
			l := TaxLine{Label: name + " (" + a.Treatment() + ")", Amount: Dollars(a.TaxCents)}
			if detailed {
				l.Base = Dollars(a.Net)
			}
			if inclusive {
				l.Label = "Includes " + inline + " (" + a.Treatment() + ")"
				notes = append(notes, l)
			} else {
				added = append(added, l)
			}
		} else if detailed && a.Net > 0 {
			l := TaxLine{Label: "Sold with no " + inline, Amount: Dollars(a.Net)}
			if a.Kind != TaxTaxable {
				l.Label = a.Treatment()
			}
			notes = append(notes, l)
		}
	}
	return added, notes
}

// TaxLines is TaxLines for the order: rate by rate when any product was sold
// in a tax category.
func (o Order) TaxLines() (added, notes []TaxLine) {
	return TaxLines(o.TaxByRate(), o.TaxInclusive, o.HasTaxCategories(), o.TaxName)
}
