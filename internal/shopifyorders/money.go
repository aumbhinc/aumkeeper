package shopifyorders

// Amounts is an order's money, worked out from its lines and set against
// the file's own total. All in cents.
type Amounts struct {
	Lines     int64 // the lines after their own discounts
	Discount  int64 // money off the whole order, beyond the line discounts
	Shipping  int64
	Tax       int64
	Inclusive bool  // the tax is already inside the prices
	Total     int64 // the file's own total, or the sum when it has none
	// Adds is whether the parts come to Total. When they don't, the file's
	// amounts are kept as they are and the owner is told.
	Adds bool
}

// Sum is what the parts of a come to.
func (a Amounts) Sum() int64 {
	s := a.Lines - a.Discount + a.Shipping
	if !a.Inclusive {
		s += a.Tax
	}
	return s
}

// Settle works out how the file's amounts fit together. The file doesn't say
// whether its discount includes the money off single lines, or whether its
// prices include the tax, so each reading is tried and the one that comes to
// the file's own total is used. Nothing is adjusted to make it fit.
func (o Order) Settle() Amounts {
	var a Amounts
	var off int64
	for _, l := range o.Lines {
		a.Lines += l.Total()
		off += l.Discount
	}
	val := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	a.Discount, a.Shipping, a.Tax = val(o.Discount), val(o.Shipping), val(o.Tax)
	try := []int64{a.Discount}
	if off > 0 && a.Discount >= off {
		try = append(try, a.Discount-off)
	}
	// Shopify's subtotal is after every discount. It settles the discount
	// when the file has no column for it.
	if o.Discount == nil && o.Subtotal != nil && *o.Subtotal < a.Lines {
		try = append(try, a.Lines-*o.Subtotal)
	}
	if o.Total == nil {
		// Without a total there is nothing to check the reading against.
		if o.Subtotal != nil && a.Lines-*o.Subtotal >= 0 {
			a.Discount = a.Lines - *o.Subtotal
		}
		if a.Discount > a.Lines {
			a.Discount = 0
			a.Total = a.Sum()
			return a
		}
		a.Total, a.Adds = a.Sum(), true
		return a
	}
	a.Total = *o.Total
	for _, inclusive := range []bool{false, true} {
		for _, d := range try {
			b := a
			b.Discount, b.Inclusive = d, inclusive
			if d >= 0 && d <= a.Lines && b.Sum() == a.Total {
				b.Adds = true
				return b
			}
		}
		if a.Tax == 0 {
			break
		}
	}
	return a
}
