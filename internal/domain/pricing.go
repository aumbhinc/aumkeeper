package domain

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
)

// Money on a sale is worked out in whole cents so totals never drift.
// The new order page repeats these exact rules in JavaScript to show the
// total as the cashier builds the sale; the server's result is the one
// that is stored and charged.

// MaxSalesTaxRate is the highest sales tax rate a workspace may set, in
// percent.
const MaxSalesTaxRate = 30

// TaxSettings is what a business charges and prints as its tax (#1339).
// Name is "" for the usual name in its country; Number is its registration
// number, "" when it has none to print. Rate is in percent, 0 for no tax.
type TaxSettings struct {
	Name, Number string
	Rate         float64
}

// Discount is money off a line or a whole order: a percentage or a fixed
// amount. The zero value is no discount.
type Discount struct {
	Percent float64 // 0–100; used when Amount is 0
	Amount  float64 // dollars
}

// IsZero reports whether the discount takes nothing off.
func (d Discount) IsZero() bool { return d.Percent == 0 && d.Amount == 0 }

// String writes the discount the way a cashier types it: "10%" or "2.50".
func (d Discount) String() string {
	switch {
	case d.Amount > 0:
		return strconv.FormatFloat(d.Amount, 'f', 2, 64)
	case d.Percent > 0:
		return strconv.FormatFloat(d.Percent, 'f', -1, 64) + "%"
	}
	return ""
}

// ErrDiscountFormat is returned by ParseDiscount for text it cannot read.
var ErrDiscountFormat = errors.New(`enter a discount such as 10% or 2.50`)

// ParseDiscount reads a discount typed by a person: "10%", "10 %",
// "$2.50", "2.50" or "" (none).
func ParseDiscount(s string) (Discount, error) {
	s = strings.NewReplacer("$", "", ",", "", " ", "").Replace(strings.TrimSpace(s))
	if s == "" {
		return Discount{}, nil
	}
	if p, ok := strings.CutSuffix(s, "%"); ok {
		v, err := strconv.ParseFloat(p, 64)
		if err != nil || math.IsNaN(v) || v < 0 || v > 100 {
			return Discount{}, ErrDiscountFormat
		}
		return Discount{Percent: v}, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e9 {
		return Discount{}, ErrDiscountFormat
	}
	return Discount{Amount: math.Round(v*100) / 100}, nil
}

// ParseDiscountIn reads a discount for a business in c. In US dollars it is
// ParseDiscount. In any other currency an amount off is read by c, whose
// error is a *currency.InputError, and a percentage is digits and "%" only.
func ParseDiscountIn(c currency.Currency, s string) (Discount, error) {
	if p, ok := strings.CutSuffix(strings.TrimSpace(s), "%"); ok && !c.UsesUSReaders() {
		if strings.Trim(p, "0123456789. ") != "" {
			return Discount{}, ErrDiscountFormat
		}
		return ParseDiscount(s)
	}
	plain, err := c.Plain(s)
	if err != nil {
		return Discount{}, err
	}
	return ParseDiscount(plain)
}

// Cents converts dollars to whole cents, rounding half away from zero.
func Cents(v float64) int64 { return int64(math.Round(v * 100)) }

// Dollars converts cents back to dollars.
func Dollars(c int64) float64 { return float64(c) / 100 }

// DecimalString writes cents as a plain decimal ("12.50", "-0.05") for SQL
// NUMERIC parameters.
func DecimalString(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return fmt.Sprintf("%s%d.%02d", sign, c/100, c%100)
}

// off works out a discount on base cents (half-up for percentages).
func (d Discount) off(base int64) int64 {
	if d.Amount > 0 {
		return Cents(d.Amount)
	}
	if d.Percent > 0 {
		return (base*int64(math.Round(d.Percent*1000)) + 50000) / 100000
	}
	return 0
}

// PriceLine is one line to price: the catalog price in cents, how many,
// and any discount on the line.
type PriceLine struct {
	UnitCents int64
	Quantity  int
	Discount  Discount
}

// PricedLine is a line's money: Gross = unit × quantity, Net = Gross −
// Discount.
type PricedLine struct {
	Gross, Discount, Net int64
}

// SaleTotals is a sale's money, all in cents.
//
//	ItemsGross    sum of unit × quantity
//	ItemDiscounts sum of line discounts
//	Subtotal      ItemsGross − ItemDiscounts
//	OrderDiscount money off the subtotal
//	Tax           TaxRate% of (Subtotal − OrderDiscount), half-up; 0 when exempt
//	Total         Subtotal − OrderDiscount + Tax
type SaleTotals struct {
	ItemsGross, ItemDiscounts, Subtotal, OrderDiscount, Tax, Total int64
}

// PriceError says which part of a sale cannot be priced. Line is the
// line's index, or -1 for the order discount.
type PriceError struct {
	Line int
	Msg  string
}

func (e *PriceError) Error() string { return e.Msg }

// PriceSale applies line discounts, then the order discount, then sales
// tax at taxRate percent (unless exempt). A discount larger than what it
// applies to is a *PriceError.
func PriceSale(lines []PriceLine, orderDiscount Discount, taxRate float64, exempt bool) ([]PricedLine, SaleTotals, error) {
	var t SaleTotals
	out := make([]PricedLine, len(lines))
	for i, l := range lines {
		gross := l.UnitCents * int64(l.Quantity)
		d := l.Discount.off(gross)
		if d > gross {
			return nil, SaleTotals{}, &PriceError{Line: i, Msg: "A line's discount can't be more than the line."}
		}
		out[i] = PricedLine{Gross: gross, Discount: d, Net: gross - d}
		t.ItemsGross += gross
		t.ItemDiscounts += d
	}
	t.Subtotal = t.ItemsGross - t.ItemDiscounts
	t.OrderDiscount = orderDiscount.off(t.Subtotal)
	if t.OrderDiscount > t.Subtotal {
		return nil, SaleTotals{}, &PriceError{Line: -1, Msg: "The order discount can't be more than the subtotal."}
	}
	if !exempt && taxRate > 0 {
		t.Tax = ((t.Subtotal-t.OrderDiscount)*int64(math.Round(taxRate*1000)) + 50000) / 100000
	}
	t.Total = t.Subtotal - t.OrderDiscount + t.Tax
	return out, t, nil
}
