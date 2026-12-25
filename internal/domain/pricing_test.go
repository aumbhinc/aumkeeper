package domain

import (
	"errors"
	"testing"
)

func TestParseDiscount(t *testing.T) {
	for in, want := range map[string]Discount{
		"":        {},
		"10%":     {Percent: 10},
		" 12.5 %": {Percent: 12.5},
		"2.5":     {Amount: 2.5},
		"$1,000":  {Amount: 1000},
		"0.005":   {Amount: 0.01},
	} {
		got, err := ParseDiscount(in)
		if err != nil || got != want {
			t.Errorf("ParseDiscount(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"abc", "-1", "101%", "%", "NaN", "1e12"} {
		if _, err := ParseDiscount(bad); !errors.Is(err, ErrDiscountFormat) {
			t.Errorf("ParseDiscount(%q) should fail", bad)
		}
	}
	if s := (Discount{Percent: 7.5}).String(); s != "7.5%" {
		t.Errorf("percent string: %q", s)
	}
	if s := (Discount{Amount: 3}).String(); s != "3.00" {
		t.Errorf("amount string: %q", s)
	}
}

func TestPriceSale(t *testing.T) {
	lines := []PriceLine{
		{UnitCents: 1299, Quantity: 3},                                 // 38.97
		{UnitCents: 450, Quantity: 2, Discount: Discount{Amount: 1}},   // 9.00 − 1.00
		{UnitCents: 999, Quantity: 1, Discount: Discount{Percent: 15}}, // 9.99 − 1.50 (1.4985 half-up)
	}
	priced, tot, err := PriceSale(lines, Discount{Percent: 10}, SaleTax{Rate: 8.25})
	if err != nil {
		t.Fatal(err)
	}
	if l := priced[1]; l.Gross != 900 || l.Discount != 100 || l.Net != 800 || priced[2].Discount != 150 {
		t.Fatalf("lines: %+v", priced)
	}
	want := SaleTotals{ItemsGross: 5796, ItemDiscounts: 250, Subtotal: 5546, OrderDiscount: 555, Tax: 412, Total: 5403}
	// 10% of 55.46 = 5.546 → 5.55; taxable 49.91 × 8.25% = 4.1175… → 4.12
	if tot != want {
		t.Fatalf("totals %+v, want %+v", tot, want)
	}

	_, tot, _ = PriceSale(lines, Discount{}, SaleTax{})
	if tot.Tax != 0 || tot.Total != tot.Subtotal {
		t.Errorf("exempt sale should have no tax: %+v", tot)
	}
	_, tot, _ = PriceSale([]PriceLine{{UnitCents: 1000, Quantity: 1}}, Discount{}, SaleTax{Rate: 8.875})
	if tot.Tax != 89 { // 0.8875 → 0.89
		t.Errorf("three-decimal rate: tax %d", tot.Tax)
	}

	var pe *PriceError
	if _, _, err := PriceSale([]PriceLine{{UnitCents: 100, Quantity: 1, Discount: Discount{Amount: 2}}}, Discount{}, SaleTax{}); !errors.As(err, &pe) || pe.Line != 0 {
		t.Errorf("line discount above the line: %v", err)
	}
	if _, _, err := PriceSale([]PriceLine{{UnitCents: 100, Quantity: 1}}, Discount{Amount: 5}, SaleTax{}); !errors.As(err, &pe) || pe.Line != -1 {
		t.Errorf("order discount above the subtotal: %v", err)
	}
}

func TestDecimalString(t *testing.T) {
	for c, want := range map[int64]string{0: "0.00", 5: "0.05", 1250: "12.50", -7: "-0.07"} {
		if got := DecimalString(c); got != want {
			t.Errorf("DecimalString(%d) = %q", c, got)
		}
	}
}
