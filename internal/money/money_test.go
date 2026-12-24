package money

import "testing"

func TestParse(t *testing.T) {
	ok := map[string]Cents{"18.50": 1850, "18": 1800, "$18.5": 1850, "0.01": 1, "18.10": 1810, " $0.00 ": 0}
	for in, want := range ok {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "1.234", "1.", ".5", "-3", "1e3", "1,000", "NaN", "$", "1234567890123",
		"$ 5", "$$5", "5$", "-$5", "+5", "5 USD", "USD 5", "Rs 5", "५", "€5"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted, want error", in)
		}
	}
}

func TestGross(t *testing.T) {
	cases := []struct {
		rate  Cents
		hours Hours
		want  Cents
	}{
		{1850, 4000, 74000}, // $18.50 × 40.00 h
		{1850, 725, 13413},  // $18.50 × 7.25 h = 13412.5 cents → half up to 13413
		{1000, 1, 10},       // $10 × 0.01 h = $0.10 → 10 cents
		{1000, 5, 50},       // $10 × 0.05 h = $0.50
		{1005, 50, 503},     // $10.05 × 0.50 h = 5.025 → half up to 5.03
		{1000, 0, 0},
	}
	for _, c := range cases {
		if got := Gross(c.rate, c.hours); got != c.want {
			t.Errorf("Gross(%d, %d) = %d, want %d", c.rate, c.hours, got, c.want)
		}
	}
}

func TestStringAndNegative(t *testing.T) {
	if s := Cents(123450).String(); s != "$1,234.50" {
		t.Errorf("String = %q", s)
	}
	if s := Cents(5).String(); s != "$0.05" {
		t.Errorf("String = %q", s)
	}
	if s := Cents(-1000000).String(); s != "-$10,000.00" {
		t.Errorf("String = %q", s)
	}
	if g := Gross(-1850, 100); g != -1850 {
		t.Errorf("negative Gross = %d", g)
	}
}
