package currency

import (
	"math"
	"testing"
)

func TestFormat(t *testing.T) {
	for _, tc := range []struct {
		code string
		v    float64
		want string
	}{
		{"USD", 0, "$0.00"},
		{"USD", 1234.5, "$1,234.50"},
		{"USD", 1234567.891, "$1,234,567.89"},
		{"USD", -12, "-$12.00"},
		{"USD", -0.001, "$0.00"},
		{"NPR", 0, "Rs 0.00"},
		{"NPR", 999, "Rs 999.00"},
		{"NPR", 1000, "Rs 1,000.00"},
		{"NPR", 99999.99, "Rs 99,999.99"},
		{"NPR", 123456.5, "Rs 1,23,456.50"},
		{"NPR", 12345678, "Rs 1,23,45,678.00"},
		{"NPR", 1234567890, "Rs 1,23,45,67,890.00"},
		{"NPR", -250, "-Rs 250.00"},
		{"", 5, "$5.00"},       // businesses from before the setting
		{"XYZ", 5, "XYZ 5.00"}, // unknown: never shown as dollars
	} {
		if got := For(tc.code).Format(tc.v); got != tc.want {
			t.Errorf("%s %v = %q, want %q", tc.code, tc.v, got, tc.want)
		}
	}
}

// A currency with fewer decimals needs a registry entry and nothing else.
func TestFewerDecimals(t *testing.T) {
	none := Currency{Code: "TST", Symbol: "T", Decimals: 0}
	one := Currency{Code: "TST", Symbol: "T", Decimals: 1}
	for _, tc := range []struct {
		c     Currency
		cents int64
		want  string
	}{
		{none, 123450, "T1,235"},
		{none, 123449, "T1,234"},
		{none, -49, "T0"},
		{one, 123456, "T1,234.6"},
		{one, 5, "T0.1"},
	} {
		if got := tc.c.Cents(tc.cents); got != tc.want {
			t.Errorf("%d at %d decimals = %q, want %q", tc.cents, tc.c.Decimals, got, tc.want)
		}
	}
}

func TestCentsExtremes(t *testing.T) {
	if got, want := For("USD").Cents(math.MinInt64), "-$92,233,720,368,547,758.08"; got != want {
		t.Errorf("smallest amount = %q, want %q", got, want)
	}
	if got, want := For("USD").Cents(5), "$0.05"; got != want {
		t.Errorf("five cents = %q, want %q", got, want)
	}
}

func TestRegistry(t *testing.T) {
	for code, c := range currencies {
		if c.Code != code || len(code) != 3 || c.Symbol == "" || c.Name == "" || c.Decimals < 0 || c.Decimals > 2 {
			t.Errorf("bad currency entry %q: %+v", code, c)
		}
	}
	for code, c := range countries {
		if c.Code != code || len(code) != 2 || c.Name == "" {
			t.Errorf("bad country entry %q: %+v", code, c)
		}
		if _, ok := Lookup(c.Currency); !ok {
			t.Errorf("%s starts with %q, which is not registered", c.Name, c.Currency)
		}
	}
	if us, ok := LookupCountry(DefaultCountry); !ok || us.Currency != DefaultCode || !us.Offered {
		t.Errorf("default country: %+v", us)
	}
}

// Nepal stays hidden until its money is right everywhere (#1332). The change
// that offers it (#1341) updates this test.
func TestNepalNotOfferedYet(t *testing.T) {
	for _, c := range OfferedCountries() {
		if c.Code == "NP" {
			t.Fatal("Nepal is offered before the rest of #1332 is live")
		}
	}
}

// Store pages, order messages and notes wrote US dollars without separators
// before #1335 and still do. Other currencies are written as everywhere else.
func TestPlain(t *testing.T) {
	for _, tc := range []struct {
		code  string
		cents int64
		want  string
	}{
		{"USD", 123450, "$1234.50"}, {"", 5, "$0.05"}, {"USD", 0, "$0.00"}, {"USD", -123405, "-$1234.05"},
		{"NPR", 12345600, "Rs 1,23,456.00"}, {"NPR", -500, "-Rs 5.00"}, {"XYZ", 100, "XYZ 1.00"},
	} {
		if got := For(tc.code).Plain(tc.cents); got != tc.want {
			t.Errorf("%s Plain(%d) = %q, want %q", tc.code, tc.cents, got, tc.want)
		}
		if got := For(tc.code).PlainAmount(float64(tc.cents) / 100); got != tc.want {
			t.Errorf("%s PlainAmount(%d hundredths) = %q, want %q", tc.code, tc.cents, got, tc.want)
		}
	}
}
