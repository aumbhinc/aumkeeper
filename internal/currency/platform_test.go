package currency

import "testing"

// AumKeeper's own money is US dollars for every business (#1343).
func TestPlatformMoneyIsAlwaysUSDollars(t *testing.T) {
	for _, c := range []struct{ code, symbol string }{
		{"", "$"}, {"USD", "$"}, {"NPR", "US$"}, {"XYZ", "US$"},
	} {
		p := PlatformFor(c.code)
		for got, want := range map[string]string{
			p.Symbol():         c.symbol,
			p.Price(0):         c.symbol + "0",
			p.Price(6900):      c.symbol + "69",
			p.Price(6950):      c.symbol + "69.50",
			p.Price(6900000):   c.symbol + "69,000",
			p.Amount(6900):     c.symbol + "69.00",
			p.Amount(138000):   c.symbol + "1,380.00",
			p.Amount(-1234):    "-" + c.symbol + "12.34",
			p.Plain(150000):    c.symbol + "1500.00",
			p.Plain(5):         c.symbol + "0.05",
			p.Plain(-12345678): "-" + c.symbol + "123456.78",
		} {
			if got != want {
				t.Errorf("%q: got %q, want %q", c.code, got, want)
			}
		}
	}
	// Writing platform money leaves the registry's dollar alone.
	if got := For("USD").Format(1); got != "$1.00" {
		t.Errorf("USD after PlatformFor: %q", got)
	}
}
