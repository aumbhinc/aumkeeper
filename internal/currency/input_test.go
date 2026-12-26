package currency

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		code, in string
		want     int64
	}{
		{"NPR", "Rs 1,23,456.50", 12345650},
		{"NPR", "123456.50", 12345650},
		{"NPR", "123,456.50", 12345650},
		{"NPR", "1,23,45,678", 1234567800},
		{"NPR", "12,345,678", 1234567800},
		{"NPR", "Rs.50", 5000}, // "Rs." then 50, not half a rupee
		{"NPR", "Rs. 50", 5000},
		{"NPR", "rs50", 5000},
		{"NPR", "NRs. 50", 5000},
		{"NPR", "npr 50.5", 5050},
		{"NPR", "रु 50", 5000},
		{"NPR", "रु. 50", 5000},
		{"NPR", "रू50", 5000},
		{"NPR", "₨ 50", 5000},
		{"NPR", "50 Rs", 5000},
		{"NPR", "50 Rs.", 5000},
		{"NPR", " Rs\u00a050 ", 5000}, // the space other apps paste
		{"NPR", "रु १,२३,४५६.५०", 12345650},
		{"NPR", "०", 0},
		{"NPR", "0007", 700},
		{"NPR", "-50", -5000},
		{"NPR", "-Rs 50", -5000},
		{"NPR", "Rs -50", -5000},
		{"NPR", "999,999,999,999.99", 99999999999999},
		{"USD", "$1,234.50", 123450},
		{"USD", "$ 12", 1200},
		{"USD", "USD 12.5", 1250},
		{"USD", "12.50 usd", 1250},
		{"USD", "US$12", 1200},
		{"USD", "-$3", -300},
	} {
		got, err := For(tc.code).Parse(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s %q = %d, %v; want %d", tc.code, tc.in, got, err, tc.want)
		}
	}
}

func TestParseRefusesAnotherCurrency(t *testing.T) {
	for _, tc := range []struct{ code, in, other string }{
		{"NPR", "$50", "$"},
		{"NPR", "50$", "$"},
		{"NPR", "-$50", "$"},
		{"NPR", "$-50", "$"},
		{"NPR", "US$ 50", "$"},
		{"NPR", "usd 50", "USD"},
		{"NPR", "50 USD", "USD"},
		{"NPR", "50.25USD", "USD"},
		{"NPR", "Rs $50", "$"},
		{"NPR", "Rs 50 USD", "USD"},
		{"NPR", "₹50", "₹"},
		{"NPR", "€50", "€"},
		{"NPR", "$", "$"},
		{"USD", "Rs 50", "Rs"},
		{"USD", "Rs. 50", "Rs"},
		{"USD", "रु50", "रु"},
		{"USD", "50 NPR", "NPR"},
	} {
		_, err := For(tc.code).Parse(tc.in)
		var ie *InputError
		if !errors.As(err, &ie) || ie.Other != tc.other {
			t.Errorf("%s %q: %v, want the other currency %q named", tc.code, tc.in, err, tc.other)
		}
	}
	_, err := For("NPR").Parse("$50")
	if want := "Amounts here are in Rs, not $. Enter the amount in Rs, such as Rs 1,23,456.50."; err.Error() != want {
		t.Errorf("message = %q, want %q", err, want)
	}
}

func TestParseRefusesUnclearAmounts(t *testing.T) {
	for _, in := range []string{
		"", " ", "Rs", "Rs.", "-", ".", ",", "abc", "INR 50", "Rs 50 Rs", "Rs Rs 50", "--5", "-Rs -5", "+5",
		".50", "Rs .50", "Rs..50", "50.", "1.234", "1.2.3", "1 234", "1e3", "0x10", "1_000", "NaN", "Inf", "10%", "500/-",
		"1,2,3", "1,23", "12,34", "123,45,678", "1,23,45", ",500", "500,", "1,,000", "1,234,56,789", "1.23,456",
		"१5", "5१", "१.5", "٣", "\xff50", "５",
	} {
		if n, err := For("NPR").Parse(in); err == nil {
			t.Errorf("NPR %q = %d, want refused", in, n)
		}
	}
	// Lakh commas and Devanagari digits are not US dollars.
	for _, in := range []string{"1,23,456.50", "५०", "1.234"} {
		if n, err := For("USD").Parse(in); err == nil {
			t.Errorf("USD %q = %d, want refused", in, n)
		}
	}
	for _, in := range []string{"1234567890123", "Rs " + strings.Repeat("9", 400), "1,234,567,890,123"} {
		_, err := For("NPR").Parse(in)
		var ie *InputError
		if !errors.As(err, &ie) || !ie.TooLarge {
			t.Errorf("NPR %.20q: %v, want too large", in, err)
		}
	}
}

// A currency shown without decimals doesn't take them.
func TestParseFewerDecimals(t *testing.T) {
	none := Currency{Code: "TST", Symbol: "T"}
	if n, err := none.Parse("1,500"); err != nil || n != 150000 {
		t.Errorf("1,500 = %d, %v", n, err)
	}
	if n, err := none.Parse("1500.5"); err == nil {
		t.Errorf("1500.5 = %d, want refused", n)
	}
}

// What the app prints can be typed back.
func TestParseReadsWhatIsPrinted(t *testing.T) {
	for _, c := range All() {
		for _, n := range []int64{0, 5, 100, 99999, 100000, 12345650, 123456789012, 99999999999999, -5, -12345650} {
			if got, err := c.Parse(c.Cents(n)); err != nil || got != n {
				t.Errorf("%s %q = %d, %v; want %d", c.Code, c.Cents(n), got, err, n)
			}
		}
	}
}

func TestPlainTyped(t *testing.T) {
	// US text is never touched, however odd: each form keeps its own reader.
	for _, code := range []string{"", "USD"} {
		for _, in := range []string{"", " ", "$12.50", " 12.50 ", "1,2,3", "$$5", "Rs 50", "१२", "1e3", "NaN", "\xff"} {
			if got, err := For(code).PlainTyped(in); err != nil || got != in {
				t.Errorf("%q %q became %q, %v", code, in, got, err)
			}
		}
	}
	for in, want := range map[string]string{
		"": "", "  ": "  ", "Rs 1,23,456.50": "123456.50", "50": "50.00", "-Rs 0.05": "-0.05", "०.५": "0.50",
	} {
		if got, err := For("NPR").PlainTyped(in); err != nil || got != want {
			t.Errorf("NPR %q became %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := For("NPR").PlainTyped("$50"); err == nil || got != "" {
		t.Errorf("NPR $50 became %q, %v", got, err)
	}
	// A currency this version doesn't know takes plain numbers, never dollars.
	if got, err := For("XYZ").PlainTyped("1,234.5"); err != nil || got != "1234.50" {
		t.Errorf("XYZ = %q, %v", got, err)
	}
	if _, err := For("XYZ").PlainTyped("$50"); err == nil {
		t.Error("XYZ took dollars")
	}
}

func TestEveryCurrencyCanBeTyped(t *testing.T) {
	for _, c := range All() {
		for _, mark := range []string{c.Code, strings.TrimSpace(c.Symbol)} {
			if n, err := c.Parse(mark + " 5"); err != nil || n != 500 {
				t.Errorf("%s doesn't read %q: %v. Add it to typedMarks", c.Code, mark+" 5", err)
			}
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"Rs 1,23,456.50", "रु १२", "-$5", "999999999999.99", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, c := range All() {
			n, err := c.Parse(s)
			if err != nil {
				continue
			}
			if n > 1e14 || n < -1e14 || n == math.MinInt64 {
				t.Fatalf("%s %q = %d", c.Code, s, n)
			}
			if again, err := c.Parse(c.Cents(n)); err != nil || again != n {
				t.Fatalf("%s %q = %d, printed and read back as %d, %v", c.Code, s, n, again, err)
			}
			if c.Code == "NPR" && strings.ContainsAny(s, "$€₹") {
				t.Fatalf("%q was taken as rupees", s)
			}
		}
	})
}
