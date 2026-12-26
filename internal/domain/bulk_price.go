package domain

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// Changing many prices at once (#1712). This file has the arithmetic: all of
// it in whole cents, so no price is ever a fraction off. Which products, and
// saving, are in repository/bulk_price.go.

// The price that changes. Each is a price of its own: changing one never
// changes another.
const (
	PriceShelf     = "price" // what a sale at the counter charges
	PriceOnline    = "online"
	PriceWholesale = "wholesale"
)

// How it changes.
const (
	PriceByPercent = "percent" // Amount in hundredths of a percent, below 0 for down
	PriceByAmount  = "amount"  // Amount in cents, below 0 for down
	PriceToMargin  = "margin"  // Amount is the margin in hundredths of a percent
	PriceToShelf   = "shelf"   // the same as the shelf price
)

// What the new price ends in.
const (
	EndAny   = ""   // to the cent
	EndNine  = "9"  // 4.29
	End99    = "99" // 4.99
	EndWhole = "00" // 5.00
)

// Why a product is left out. Kept in place of a new price.
const (
	PriceLeftNoCost  = "no cost"
	PriceLeftNoPrice = "no price"
	PriceLeftRange   = "out of range"
)

// PriceMaxCents is the highest price a product can have.
const PriceMaxCents = 999_999_999_999

// PriceChange is one change to many prices.
type PriceChange struct {
	Price  string
	Action string
	Amount int64
	End    string
}

// PriceKinds are the prices that can change, in the order they are listed.
var PriceKinds = []BulkOption{{PriceShelf, "Price"}, {PriceOnline, "Online price"}, {PriceWholesale, "Wholesale price"}}

// PriceEnds are the endings in the order they are listed.
var PriceEnds = []BulkOption{{EndAny, "Exact, to the cent"}, {EndNine, "Ends in 9, like 4.29"}, {End99, "Ends in 99, like 4.99"}, {EndWhole, "Whole amount, like 5.00"}}

func hasOption(list []BulkOption, v string) bool {
	return slices.ContainsFunc(list, func(o BulkOption) bool { return o.Value == v })
}

// Check refuses a change that can't be used, in words for the page.
func (c PriceChange) Check() error {
	switch {
	case !hasOption(PriceKinds, c.Price):
		return BulkInputError("Choose which price to change.")
	case !hasOption(PriceEnds, c.End):
		return BulkInputError("Choose what the new prices end in.")
	}
	switch c.Action {
	case PriceByPercent:
		if c.Amount == 0 || c.Amount < -9000 || c.Amount > 100000 {
			return BulkInputError("Enter a percent: up to 90 to lower prices, up to 1000 to raise them.")
		}
	case PriceByAmount:
		if c.Amount == 0 || c.Amount < -PriceMaxCents || c.Amount > PriceMaxCents {
			return BulkInputError("Enter an amount above zero.")
		}
	case PriceToMargin:
		if c.Amount < 100 || c.Amount > 9500 {
			return BulkInputError("Enter a margin from 1 to 95 percent.")
		}
	case PriceToShelf:
		if c.Price == PriceShelf {
			return BulkInputError("Choose the online or wholesale price to match with the shelf price.")
		}
		if c.End != EndAny {
			return BulkInputError("The same as the shelf price can't have another ending.")
		}
	default:
		return BulkInputError("Choose how to change the prices.")
	}
	return nil
}

// Code is the change as text, for bulk_edits.new_value.
func (c PriceChange) Code() string {
	return c.Action + ":" + strconv.FormatInt(c.Amount, 10) + ":" + c.End
}

// PriceChangeOf reads what Code wrote.
func PriceChangeOf(price, code string) (PriceChange, bool) {
	p := strings.Split(code, ":")
	if len(p) != 3 {
		return PriceChange{}, false
	}
	n, err := strconv.ParseInt(p[1], 10, 64)
	c := PriceChange{Price: price, Action: p[0], Amount: n, End: p[2]}
	return c, err == nil && c.Check() == nil
}

// After is the new price in cents of a product whose price now is before,
// whose shelf price is shelf and whose recorded cost is cost, 0 for unknown.
// tax is how the product is taxed. left says why there is no new price.
//
// Halves round up. An ending takes the nearest price with it, but a raise
// never lowers a price and a cut never raises one; a margin always takes the
// next one up, so the margin asked for is reached.
func (c PriceChange) After(before, shelf, cost int64, tax SaleTax) (after int64, left string) {
	if before <= 0 && c.Action != PriceToMargin && c.Action != PriceToShelf {
		return 0, PriceLeftNoPrice
	}
	switch c.Action {
	case PriceByPercent:
		after = c.ends(before, mulDiv(before, 10000+c.Amount, 10000, false))
	case PriceByAmount:
		after = c.ends(before, before+c.Amount)
	case PriceToMargin:
		if cost <= 0 {
			return 0, PriceLeftNoCost
		}
		after = endUp(grossOf(mulDiv(cost, 10000, 10000-c.Amount, true), tax), c.End)
	case PriceToShelf:
		if shelf <= 0 {
			return 0, PriceLeftNoPrice
		}
		after = shelf
	}
	if after <= 0 || after > PriceMaxCents {
		return 0, PriceLeftRange
	}
	return after, ""
}

// mulDiv is a*b/c without overflow, rounded half up, or up.
func mulDiv(a, b, c int64, up bool) int64 {
	n := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	if up {
		n.Add(n, big.NewInt(c-1))
	} else {
		n.Mul(n, big.NewInt(2)).Add(n, big.NewInt(c))
		c *= 2
	}
	return n.Div(n, big.NewInt(c)).Int64()
}

// grossOf is the lowest price that leaves the business net cents once the
// tax inside it is taken out. Without tax inside, that is net itself.
func grossOf(net int64, tax SaleTax) int64 {
	rate := int64(math.Round(tax.Rate * 1000))
	if !tax.Inclusive || rate <= 0 {
		return net
	}
	p := mulDiv(net, 100000+rate, 100000, false)
	for p-tax.On(p) >= net && p > 0 {
		p--
	}
	for p-tax.On(p) < net {
		p++
	}
	return p
}

func endStep(end string) (step, rest int64) {
	switch end {
	case EndNine:
		return 10, 9
	case End99:
		return 100, 99
	case EndWhole:
		return 100, 0
	}
	return 1, 0
}

// endUp is the lowest price from v up with the ending; endDown the highest
// from v down.
func endUp(v int64, end string) int64 {
	step, rest := endStep(end)
	return v + ((rest-v)%step+step)%step
}

func endDown(v int64, end string) int64 {
	step, rest := endStep(end)
	return v - ((v-rest)%step+step)%step
}

// ends gives v the ending without crossing before.
func (c PriceChange) ends(before, v int64) int64 {
	if v <= 0 {
		return v
	}
	up, down := endUp(v, c.End), endDown(v, c.End)
	near := up
	if v-down < up-v {
		near = down
	}
	if c.Amount > 0 && near < before {
		near = up
	}
	if c.Amount < 0 && near > before {
		near = down
	}
	return near
}

// Kept is what the business keeps of a price in cents, less the tax inside.
func Kept(price int64, tax SaleTax) int64 {
	if !tax.Inclusive {
		return price
	}
	return price - tax.On(price)
}

// PriceBelowCost reports whether a price loses money on every sale. A cost
// of 0 is unknown, so it is never below that.
func PriceBelowCost(price, cost int64, tax SaleTax) bool {
	return cost > 0 && price > 0 && Kept(price, tax) < cost
}

// PriceMargin is the share of what is kept that is left after the cost, in
// hundredths of a percent, rounded down. ok is false when price or cost is
// not known.
func PriceMargin(price, cost int64, tax SaleTax) (margin int64, ok bool) {
	kept := Kept(price, tax)
	if cost <= 0 || kept <= 0 {
		return 0, false
	}
	n := new(big.Int).Mul(big.NewInt(kept-cost), big.NewInt(10000))
	return n.Div(n, big.NewInt(kept)).Int64(), true // Euclidean: down, below 0 too
}

// PriceChangeLine is one product of a change: its price before and after, or why
// it is left out.
type PriceChangeLine struct {
	ProductID     int64
	Name, SKU     string
	Before, After int64
	Cost          int64
	Tax           SaleTax
	Left          string // why there is no new price
	State         string // BulkChangePrepared and so on
	Moved         bool   // the price is no longer Before, so it stays as it is
}

// BelowCost reports whether the new price loses money.
func (l PriceChangeLine) BelowCost() bool {
	return l.Left == "" && !l.Moved && PriceBelowCost(l.After, l.Cost, l.Tax)
}

// PricesAgreed names the products an owner accepts a price below cost for.
// The page sends it back, so a product that wasn't shown as one is never
// saved below its cost. It is "" for none.
func PricesAgreed(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	ids = slices.Sorted(slices.Values(ids))
	h := sha256.New()
	for _, id := range ids {
		h.Write([]byte(strconv.FormatInt(id, 10) + ","))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Big reports whether the price changes by more than half.
func (l PriceChangeLine) Big() bool {
	return l.Left == "" && l.Before > 0 && max(l.After-l.Before, l.Before-l.After)*2 > l.Before
}

// SortPriceChanges puts what the owner should look at first: below cost, big
// changes, left out, then the rest by name.
func SortPriceChanges(lines []PriceChangeLine) {
	rank := func(l PriceChangeLine) int {
		switch {
		case l.BelowCost():
			return 0
		case l.Big():
			return 1
		case l.Left != "" || l.Moved:
			return 2
		}
		return 3
	}
	slices.SortStableFunc(lines, func(a, b PriceChangeLine) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ProductID, b.ProductID))
	})
}
