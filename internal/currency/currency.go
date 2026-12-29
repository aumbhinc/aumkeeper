// Package currency is the one place that knows how each currency is written
// (#1333). Adding a currency or a country means adding an entry here;
// nothing else in AumKeeper should print a currency symbol.
//
// AumKeeper never converts an amount and holds no exchange rates: a business
// has one currency, and its amounts are stored as plain numbers of it.
package currency

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// Currency is how one currency is written.
type Currency struct {
	Code   string // ISO 4217, such as "NPR"
	Name   string // "Nepalese rupee"
	Symbol string // put before the digits, with its space if it has one: "$", "Rs "
	// Signs are what people write for it on a price or an invoice, usual
	// ones first. Another currency may share one ("$"). They tell Aum which
	// signs mean the business's currency and which never do (#1342).
	Signs []string
	// Decimals is how many decimal places are shown, 0 to 2. Amounts are
	// stored to two places, so a currency that needs three cannot be added
	// without changing the columns first.
	Decimals int
	// Lakh groups digits the South Asian way: 12,34,567 instead of 1,234,567.
	Lakh bool
}

// Country is a country a business can be in.
type Country struct {
	Code     string // ISO 3166-1 alpha-2, such as "NP"
	Name     string
	Currency string // the currency a new business there starts with
	// Offered is whether owners can choose it. A country stays off until
	// every page, message and record handles its currency.
	Offered bool

	// How the tax on sales reads there (#1339); see Tax. SuggestedTaxRate
	// is a published standard rate, offered to the owner and never saved
	// without them.
	TaxName           string
	TaxNumberLabel    string
	SuggestedTaxRate  float64
	TaxByRegistration bool
	// RateNote is said beside the rate where one rate doesn't fit every
	// product; "" says nothing.
	RateNote string
	// PurchaseTaxNote is what an owner should know before saying whether the
	// tax suppliers charge can be claimed back (#1538); "" says nothing.
	PurchaseTaxNote string

	// YearMonth and YearDay start the financial year that is usual there
	// (#1535): a suggestion, never saved without the owner. YearNote says
	// what an owner should know before using it.
	YearMonth, YearDay int
	YearNote           string
	// AccountantNote is what a local accountant should confirm, shown while
	// AumKeeper's own knowledge of the country's rules is limited.
	AccountantNote string
}

// What a business has when none was chosen: every business before #1333.
const (
	DefaultCountry = "US"
	DefaultCode    = "USD"
)

var currencies = map[string]Currency{
	"USD": {Code: "USD", Name: "US dollar", Symbol: "$", Signs: []string{"$", "¢"}, Decimals: 2},
	// "Rs" rather than "रु": the built-in PDF fonts cannot print Devanagari.
	"NPR": {Code: "NPR", Name: "Nepalese rupee", Symbol: "Rs ", Signs: []string{"Rs", "NRs", "₨", "रु", "रू", "rupees"}, Decimals: 2, Lakh: true},
}

var countries = map[string]Country{
	"US": {Code: "US", Name: "United States", Currency: "USD", Offered: true,
		TaxName: "Sales tax", TaxNumberLabel: "Tax registration no.",
		PurchaseTaxNote: "In the United States, sales tax you pay is usually not claimed back. Stock bought to resell is usually bought without it.",
		YearMonth:       1, YearDay: 1},
	// Off until the rest of Operation Aum Global is live (#1341 turns it on).
	"NP": {Code: "NP", Name: "Nepal", Currency: "NPR",
		TaxName: "VAT", TaxNumberLabel: "PAN/VAT no.", SuggestedTaxRate: 13, TaxByRegistration: true,
		RateNote:        "13% is the standard rate, not the only one: some supplies have a lower rate, a zero rate or are exempt. Ask your accountant which apply to you.",
		PurchaseTaxNote: "A business registered for VAT can usually set the VAT on its purchases against the VAT it collects. Some purchases are limited or not allowed.",
		// Shrawan 1 was 17 July in 2026. It can fall a day earlier or later
		// in another year, so this is a starting point and not a rule.
		YearMonth: 7, YearDay: 17,
		YearNote:       "The fiscal year starts on Shrawan 1, which was July 17 in 2026. The date can move by a day from year to year, so confirm it each year with your accountant.",
		AccountantNote: "Confirm your VAT registration, rates, invoice wording and how VAT on purchases is treated with an accountant in Nepal. AumKeeper is not certified by Nepal's Inland Revenue Department.",
	},
}

// Lookup returns a registered currency.
func Lookup(code string) (Currency, bool) {
	c, ok := currencies[code]
	return c, ok
}

// For returns the currency to print a business's amounts in. No code means
// the default. A code this version does not know is printed as the code
// itself ("XYZ 12.50"), never as dollars.
func For(code string) Currency {
	if code == "" {
		code = DefaultCode
	}
	if c, ok := currencies[code]; ok {
		return c
	}
	return Currency{Code: code, Name: code, Symbol: code + " ", Decimals: 2}
}

// All lists the registered currencies by code.
func All() []Currency {
	out := make([]Currency, 0, len(currencies))
	for _, c := range currencies {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out
}

// LookupCountry returns a registered country, offered or not.
func LookupCountry(code string) (Country, bool) {
	c, ok := countries[code]
	return c, ok
}

// OfferedCountries lists the countries an owner can choose, by name.
func OfferedCountries() []Country {
	var out []Country
	for _, c := range countries {
		if Offered(c.Code) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Format writes an amount such as 1234.5 as "$1,234.50" or "Rs 1,234.50".
// Negative amounts start with "-", and one that rounds to zero has no sign.
func (c Currency) Format(v float64) string {
	return c.Cents(int64(math.Round(v * 100)))
}

// Cents writes an amount held in hundredths, the way AumKeeper stores every
// currency, whatever number of decimals it shows.
func (c Currency) Cents(hundredths int64) string {
	neg := hundredths < 0
	n := uint64(hundredths)
	if neg {
		n = -n // correct for the smallest int64 too
	}
	// Drop the decimals this currency does not show, rounding half up.
	places := c.Decimals
	switch {
	case places <= 0:
		n, places = (n+50)/100, 0
	case places == 1:
		n = (n + 5) / 10
	default:
		places = 2
	}
	zero := n == 0
	unit := uint64(1)
	for range places {
		unit *= 10
	}
	var b strings.Builder
	if neg && !zero {
		b.WriteByte('-')
	}
	b.WriteString(c.Symbol)
	b.WriteString(c.group(strconv.FormatUint(n/unit, 10)))
	if places > 0 {
		frac := strconv.FormatUint(n%unit, 10)
		b.WriteByte('.')
		b.WriteString(strings.Repeat("0", places-len(frac)))
		b.WriteString(frac)
	}
	return b.String()
}

// Plain writes an amount held in hundredths for the store pages, order
// messages and notes that wrote dollars without separators before #1333.
// US dollars keep that form, "$1234.50", so nothing a US business or its
// customers read has changed; every other currency is written by Cents.
func (c Currency) Plain(hundredths int64) string {
	if c.Code != DefaultCode {
		return c.Cents(hundredths)
	}
	sign, n := "", uint64(hundredths)
	if hundredths < 0 {
		sign, n = "-", -n
	}
	frac := strconv.FormatUint(n%100, 10)
	return sign + c.Symbol + strconv.FormatUint(n/100, 10) + "." + strings.Repeat("0", 2-len(frac)) + frac
}

// PlainAmount is Plain for an amount such as 1234.5.
func (c Currency) PlainAmount(v float64) string { return c.Plain(int64(math.Round(v * 100))) }

// group puts thousands (or lakh) separators into a run of digits.
func (c Currency) group(digits string) string {
	var b strings.Builder
	for i, d := range digits {
		left := len(digits) - i // digits from here to the end
		if i > 0 {
			sep := left%3 == 0
			if c.Lakh {
				sep = left == 3 || (left > 3 && left%2 == 1)
			}
			if sep {
				b.WriteByte(',')
			}
		}
		b.WriteRune(d)
	}
	return b.String()
}

// Whole writes a whole amount with no decimals, such as 1667 as "$1,667" or
// "Rs 1,667". A loss starts with "−" (U+2212), as the plan pages print it.
func (c Currency) Whole(v int64) string {
	neg := v < 0
	n := uint64(v)
	if neg {
		n = -n
	}
	out := c.Symbol + c.group(strconv.FormatUint(n, 10))
	if neg {
		return "−" + out
	}
	return out
}
