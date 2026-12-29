package currency

import "testing"

func TestTaxFor(t *testing.T) {
	for _, tc := range []struct{ country, name, label, inline, number string }{
		{"US", "", "Sales tax", "sales tax", "Tax registration no."},
		{"", "", "Sales tax", "sales tax", "Tax registration no."},
		{"NP", "", "VAT", "VAT", "PAN/VAT no."},
		{"NP", "Value added tax", "Value added tax", "value added tax", "PAN/VAT no."},
		{"US", "GET", "GET", "GET", "Tax registration no."},
		{"XX", "", "Tax", "tax", "Tax registration no."},
	} {
		got := TaxFor(tc.country, tc.name, "123")
		if got.Label() != tc.label || got.Inline() != tc.inline || got.NumberLabel != tc.number || got.Number != "123" {
			t.Errorf("%s %q = %+v (%q, %q)", tc.country, tc.name, got, got.Label(), got.Inline())
		}
	}
	// Pages rendered with no business read as they always have.
	if z := (Tax{}); z.Label() != "Sales tax" || z.Inline() != "sales tax" || z.Quiet(0) {
		t.Errorf("zero tax: %q %q", z.Label(), z.Inline())
	}
	np, us := TaxFor("NP", "", ""), TaxFor("US", "", "")
	if np.SuggestedRate != 13 || us.SuggestedRate != 0 {
		t.Errorf("suggested rates: NP %v, US %v", np.SuggestedRate, us.SuggestedRate)
	}
	if !np.Quiet(0) || np.Quiet(13) || us.Quiet(0) {
		t.Error("only an unregistered business in Nepal says nothing about the tax")
	}
}

func TestCountriesNameTheirTax(t *testing.T) {
	for code, c := range countries {
		if c.TaxName == "" || c.TaxNumberLabel == "" || c.SuggestedTaxRate < 0 || c.SuggestedTaxRate > 30 {
			t.Errorf("%s has no usable tax defaults: %+v", code, c)
		}
	}
}
