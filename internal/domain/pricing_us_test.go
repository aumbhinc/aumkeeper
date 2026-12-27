package domain

import (
	"fmt"
	"testing"
)

// How a US business's discounts are read, odd ones included (#1337).
func TestUSDiscountsAreReadAsBefore(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "0": "", "12.5": "12.50", "$2.50": "2.50", "$ 2.50": "2.50", "2.50$": "2.50", "$$2": "2.00",
		"1,234.56": "1234.56", "1,2,3": "123.00", "1 234": "1234.00", "+3": "3.00", ".5": "0.50", "5.": "5.00",
		"1.234": "1.23", "1e3": "1000.00", "10%": "10%", "10 %": "10%", "$10%": "10%", "8.255%": "8.255%", "$": "",
		"-3": "no", "101%": "no", "NaN": "no", "Inf": "no", "2.50 USD": "no", "Rs 50": "no", "१२": "no", "€5": "no",
	} {
		got := "no"
		if d, err := ParseDiscount(in); err == nil {
			got = fmt.Sprint(d)
		}
		if got != want {
			t.Errorf("discount %q = %q, want %q", in, got, want)
		}
	}
}
