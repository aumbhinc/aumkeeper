package currency

import (
	"slices"
	"testing"
)

func TestForeignIn(t *testing.T) {
	for _, c := range []struct{ own, text, want string }{
		// Another currency next to a number, however it is written.
		{"NPR", "Sold 2 teas for $50", "USD"}, {"NPR", "2 teas 50$", "USD"}, {"NPR", "tea @ $ 6.50", "USD"}, {"NPR", "tea$5", "USD"},
		{"NPR", "50 USD", "USD"}, {"NPR", "50usd each", "USD"}, {"NPR", "USD 1,250.00", "USD"}, {"NPR", "USD50", "USD"}, {"NPR", "US$50", "USD"},
		{"NPR", "paid 50 dollars", "USD"}, {"NPR", "$.50 each", "USD"}, {"NPR", "50¢", "USD"},
		{"NPR", "₹50", "INR"}, {"NPR", "Rs 50 INR", "INR"}, {"NPR", "INR Rs. 50", "INR"}, {"NPR", "50 pkr", "PKR"},
		{"USD", "Rs 50", "NPR"}, {"USD", "tea for rs.50 each", "NPR"}, {"USD", "Rs50", "NPR"}, {"USD", "Rs. 1,250/-", "NPR"}, {"USD", "NRs 50", "NPR"},
		{"USD", "50 rs", "NPR"}, {"USD", "50/- Rs", "NPR"}, {"USD", "50 rupees", "NPR"}, {"USD", "rupees 50", "NPR"}, {"USD", "रू 50", "NPR"}, {"USD", "रु. ५०", "NPR"}, {"USD", "₨50", "NPR"},
		{"USD", "NPR 50", "NPR"}, {"USD", "TEA 5 @ RS 50", "NPR"}, {"USD", "RS 50.00", "NPR"}, {"USD", "RS. 50", "NPR"}, {"USD", "TEA RS 50 EACH", "NPR"},
		{"USD", "C$20", "CAD"}, {"USD", "beans at c$ 20", "CAD"}, {"USD", "CA$20", "CAD"}, {"USD", "A$20", "AUD"}, {"USD", "20 A$", "AUD"},
		{"USD", "CAD $20", "CAD"}, {"USD", "$20 CAD", "CAD"}, {"USD", "20.00 AUD", "AUD"}, {"NPR", "C$20", "CAD"},
		{"USD", "€5", "EUR"}, {"USD", "5 €", "EUR"}, {"USD", "5 euros", "EUR"}, {"USD", "£5", "GBP"}, {"USD", "₿5", Other}, {"USD", "\u00a320", "GBP"},
		{"USD", "Tea $5\nRice €5", "EUR"},
		{"XYZ", "$5", "USD"}, {"XYZ", "Rs 5", "NPR"},

		// The business's own currency.
		{"NPR", "Sold 2 teas for Rs 50, Rs. 50, Rs50, 50 rs, NRs 50, रू 50, ₨50, NPR 50 and 50 rupees", ""},
		{"USD", "Sold 2 teas for $50, 50$, US$50, USD 50, $50 USD, 50 dollars and 50¢", ""}, {"", "$50", ""}, {"XYZ", "XYZ 5", ""},

		// Names, SKUs, phone numbers and words.
		{"USD", "Sell 3 cars 5 colors", ""}, {"USD", "24 hrs 7 days, 12 pairs 3 jars", ""}, {"USD", "Mrs 5 star", ""}, {"USD", "2 yrs", ""},
		{"USD", "RS232 cable x2", ""}, {"USD", "sell 1 rs 232 cable", ""}, {"USD", "RS-485 adapter 4", ""}, {"USD", "Audi RS 5 model car", ""}, {"USD", "2 RS cables", ""},
		{"USD", "SKU RS50, 3 of them", ""}, {"USD", "sku: AUD100", ""}, {"USD", "INR-50 filter", ""}, {"USD", "Rs50-B", ""}, {"USD", "ABC-INR 50", ""}, {"USD", "5 CAD-10 cutters", ""},
		{"NPR", "USD-50 cable", ""}, {"NPR", "USD50X adapter", ""}, {"NPR", "usdt 50", ""}, {"NPR", "5 usb 3 cables", ""}, {"NPR", "Ca$h box 5", ""}, {"NPR", "dollar store plates", ""},
		{"USD", "call +977 1 4123456 or (555) 010-9999", ""}, {"NPR", "call +1 (555) 010-9999", ""}, {"USD", "try 2 of all 5, top 10, cup 12", ""},
		{"USD", "5 pounds of sugar", ""}, {"USD", "S $5", ""}, {"USD", "Tea 50\nRs", ""}, {"USD", "", ""},
	} {
		if got := For(c.own).ForeignIn(c.text); got != c.want {
			t.Errorf("%s: %q = %q, want %q", c.own, c.text, got, c.want)
		}
	}
}

func TestSigns(t *testing.T) {
	for _, c := range All() {
		if len(c.Signs) == 0 || !c.uses(c.Symbol) && !c.uses(c.Signs[0]) {
			t.Errorf("%s has no usable signs: %v", c.Code, c.Signs)
		}
		for _, s := range c.OtherSigns() {
			if slices.Contains(c.Signs, s) {
				t.Errorf("%s lists its own %q as another's", c.Code, s)
			}
		}
	}
	if !Known("USD") || !Known("INR") || Known("ZZZ") || Known(Other) {
		t.Error("Known")
	}
}

func TestNamesOther(t *testing.T) {
	for _, c := range []struct {
		own, name string
		want      bool
	}{
		{"USD", "Euro plug adapter", true}, {"USD", "AED trainer", true}, {"USD", "CAD drawing", true}, {"USD", "SAR tin", true},
		{"USD", "INR cable", true}, {"USD", "€5 Gift Card", true}, {"USD", "INR 40", true}, {"NPR", "Dollar store plates", true},
		{"USD", "Euro", false}, {"USD", "EUR", false}, {"USD", "€", false}, {"USD", "Green Tea", false}, {"USD", "$5 Gift Card", false},
		{"USD", "RS232 cable", true}, {"NPR", "Rs 10 pack", false}, {"USD", "", false},
	} {
		if got := For(c.own).NamesOther(c.name); got != c.want {
			t.Errorf("%s: %q = %v, want %v", c.own, c.name, got, c.want)
		}
	}
}
