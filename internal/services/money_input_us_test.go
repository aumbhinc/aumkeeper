package services

import (
	"fmt"
	"testing"
)

// How a US business's payments, imported prices and targets are read (#1337).
// The three disagree; this table is here so that a change is on purpose. A
// payment that can't be read is 0, which the payment is then refused for.
func TestUSServiceAmountsAreReadAsBefore(t *testing.T) {
	for _, tc := range []struct{ in, payment, imported, target string }{
		{"", "0", "0", "blank"},
		{"0", "0", "0", "0"},
		{"12.5", "12.5", "12.5", "1250"},
		{"$12.50", "12.5", "12.5", "1250"},
		{"$ 12.50", "12.5", "12.5", "no"},
		{"$$12.50", "12.5", "no", "no"},
		{"12.50$", "12.5", "no", "no"},
		{"1,234.56", "1234.56", "1234.56", "no"},
		{"1,23,456.50", "123456.5", "no", "no"}, // #627: only thousands groups
		{"1,2,3", "123", "no", "no"},
		{"1 234", "1234", "no", "no"},
		{"-3", "-3", "no", "no"},
		{"+3", "3", "3", "no"},
		{".5", "0.5", "0.5", "no"},
		{"5.", "5", "5", "no"},
		{"1.234", "1.234", "1.234", "no"},
		{"1e3", "1000", "no", "no"}, // #1285
		{"NaN", "0", "no", "no"},
		{"Inf", "0", "no", "no"},
		{"12.50 USD", "0", "no", "no"},
		{"Rs 50", "0", "no", "no"},
		{"१२", "0", "no", "no"},
		{"€5", "0", "no", "no"},
		{"abc", "0", "no", "no"},
	} {
		if got := fmt.Sprint(ParseAmount(tc.in)); got != tc.payment {
			t.Errorf("payment %q = %s, want %s", tc.in, got, tc.payment)
		}
		got := "no"
		if v, msg := importMoney(tc.in, "Price"); msg == "" {
			got = fmt.Sprint(v)
		}
		if got != tc.imported {
			t.Errorf("import %q = %s, want %s", tc.in, got, tc.imported)
		}
		got = "no"
		if v, err := optionalCents(tc.in); err == nil && v == nil {
			got = "blank"
		} else if err == nil {
			got = fmt.Sprint(*v)
		}
		if got != tc.target {
			t.Errorf("target %q = %s, want %s", tc.in, got, tc.target)
		}
	}
}

func TestUSTiersAreReadAsBefore(t *testing.T) {
	for in, want := range map[string]string{
		"":                   "[]",
		"10+ 11.50":          "[{10 11.5}]",
		"10+ $11.50":         "[{10 11.5}]",
		"10 = 11.50, 24: 10": "[{10 11.5} {24 10}]",
		"10 1,20 2":          "[{10 1} {20 2}]", // a comma always starts the next price
		"10+ 1,234":          "no",
		"10+ 5;":             "[{10 5}]",
		"-1+ 5":              "[{-1 5}]", // SetTiers refuses it
		"10+ 1e3":            "[{10 1000}]",
		"10+":                "no",
		"10+ Rs 5":           "no",
	} {
		got := "no"
		if tiers, err := ParseTiers(in); err == nil {
			got = fmt.Sprint(tiers)
		}
		if got != want {
			t.Errorf("tiers %q = %s, want %s", in, got, want)
		}
	}
}
