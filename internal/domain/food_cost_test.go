package domain

import (
	"strings"
	"testing"
)

func TestBooksGap(t *testing.T) {
	bought := FoodCostMethod{Method: FoodWhenBought}
	for _, c := range []struct {
		name string
		f    FoodCosts
		want string // "" for nothing missing
	}{
		{"no food", FoodCosts{}, ""},
		{"not chosen", FoodCosts{Sales: 100}, "haven't chosen"},
		{"outside", FoodCosts{Sales: 100, Method: FoodCostMethod{Method: FoodOutside}}, "outside AumKeeper"},
		{"all posted", FoodCosts{Sales: 100, Bought: 50, Posted: 50, Method: bought}, ""},
		{"one left out", FoodCosts{Sales: 100, Bought: 80, Posted: 50, Unposted: 1, Method: bought}, "1 food purchase ($0.30)"},
		{"several left out", FoodCosts{Bought: 80, Unposted: 2, Method: bought}, "2 food purchases ($0.80)"},
		{"nothing bought", FoodCosts{Sales: 100, Method: bought}, "no food purchase is recorded"},
	} {
		got := c.f.BooksGap()
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
