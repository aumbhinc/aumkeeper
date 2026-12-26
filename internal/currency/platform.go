package currency

import "strings"

// Platform writes AumKeeper's own money (#1343): plan prices, plan orders
// and invoices, pricing notices and AI spending. It is always US dollars,
// whatever currency the business uses, and nothing is converted. A business
// that uses another currency reads "US$", so "$" or its own symbol is never
// mistaken for the price. Money the business takes or spends is not written
// with this.
type Platform struct{ usd Currency }

// PlatformFor returns the writer for a reader whose business uses the
// currency code. "" means no business (a public page or AumKeeper staff's own
// totals) and reads like a US dollar business.
func PlatformFor(code string) Platform {
	usd := currencies[DefaultCode]
	if code != "" && code != DefaultCode {
		usd.Symbol = "US$"
	}
	return Platform{usd}
}

// Symbol is "$" or "US$".
func (p Platform) Symbol() string { return p.usd.Symbol }

// Amount writes cents as "$1,380.00": totals, invoices and receipts.
func (p Platform) Amount(cents int64) string { return p.usd.Cents(cents) }

// Price writes cents as a price list does, without cents when whole: "$69".
func (p Platform) Price(cents int64) string { return strings.TrimSuffix(p.Amount(cents), ".00") }

// Plain writes cents without thousands separators, "$1500.00": AI spending
// and caps.
func (p Platform) Plain(cents int64) string { return strings.ReplaceAll(p.Amount(cents), ",", "") }
