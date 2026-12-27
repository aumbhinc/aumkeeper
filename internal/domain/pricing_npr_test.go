package domain

import (
	"errors"
	"fmt"
	"testing"

	"aumkeeper/internal/currency"
)

func TestParseDiscountIn(t *testing.T) {
	npr := currency.For("NPR")
	for in, want := range map[string]string{
		"": "", "Rs 1,250": "1250.00", "रु 50": "50.00", "50.5": "50.50", "10%": "10%", "8.255 %": "8.255%",
	} {
		if d, err := ParseDiscountIn(npr, in); err != nil || fmt.Sprint(d) != want {
			t.Errorf("%q = %q, %v; want %q", in, d, err, want)
		}
	}
	for _, in := range []string{"$5", "5 USD", "1,2,3", "1e3"} {
		if d, err := ParseDiscountIn(npr, in); !errors.As(err, new(*currency.InputError)) {
			t.Errorf("%q = %v, %v; want an input error", in, d, err)
		}
	}
	for _, in := range []string{"$10%", "101%", "%", "-5", "-5%", "१०%", "1e1%"} {
		if d, err := ParseDiscountIn(npr, in); !errors.Is(err, ErrDiscountFormat) {
			t.Errorf("%q = %v, %v; want refused", in, d, err)
		}
	}
	// US dollars go to the reader they always had.
	for _, in := range []string{"", "$2.50", "$10%", "1,2,3", "1e3", "1e1%", "-3", "Rs 5", "abc"} {
		a, errA := ParseDiscount(in)
		b, errB := ParseDiscountIn(currency.For("USD"), in)
		if a != b || errA != errB {
			t.Errorf("USD %q: %v, %v; before %v, %v", in, b, errB, a, errA)
		}
	}
}
