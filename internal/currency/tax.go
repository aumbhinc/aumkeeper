package currency

import (
	"strings"
	"unicode"
)

// Tax is how one business names the tax on its sales and identifies itself
// to the tax office (#1339). The rate is not here: it is the business's
// sales_tax_rate, and AumKeeper never sets one without being told.
//
// The zero value reads as a US business that has set nothing.
type Tax struct {
	Name        string // "Sales tax", "VAT"; empty means Label's default
	Number      string // the business's registration number, "" when not given
	NumberLabel string // what to call that number, "PAN/VAT no."
	// SuggestedRate is the standard rate to offer an owner, in percent. It
	// is only ever shown, never saved for them. 0 offers nothing.
	SuggestedRate float64
	// ByRegistration is set where only registered businesses charge the
	// tax: nothing is said about it to customers until there is a rate.
	ByRegistration bool
}

// TaxFor is a business's tax from its country and what the owner entered:
// an empty name means the usual one in that country.
func TaxFor(country, name, number string) Tax {
	if country == "" {
		country = DefaultCountry
	}
	t := Tax{Name: "Tax", NumberLabel: "Tax registration no."}
	if c, ok := countries[country]; ok {
		t = Tax{Name: c.TaxName, NumberLabel: c.TaxNumberLabel, SuggestedRate: c.SuggestedTaxRate, ByRegistration: c.TaxByRegistration}
	}
	if name != "" {
		t.Name = name
	}
	t.Number = number
	return t
}

// Label is the tax's name on its own or starting a sentence: "Sales tax".
func (t Tax) Label() string {
	if t.Name == "" {
		return countries[DefaultCountry].TaxName
	}
	return t.Name
}

// Inline is the name inside a sentence: "sales tax", but still "VAT".
func (t Tax) Inline() string { return InlineTaxName(t.Label()) }

// InlineTaxName writes a tax name for the middle of a sentence. A word that
// starts with one capital loses it; an abbreviation keeps its own.
func InlineTaxName(name string) string {
	r := []rune(name)
	if len(r) < 2 || !unicode.IsLower(r[1]) {
		return name
	}
	return strings.ToLower(string(r[0])) + string(r[1:])
}

// Quiet reports whether pages should leave the tax out: the business
// charges none, and in its country that is what being unregistered means.
func (t Tax) Quiet(rate float64) bool { return t.ByRegistration && rate <= 0 }
