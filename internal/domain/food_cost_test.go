package domain

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func foodDay(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

func TestBooksGap(t *testing.T) {
	bought := FoodCostMethod{Method: FoodWhenBought}
	outside := FoodCostMethod{Method: FoodOutside, StartsOn: foodDay(20)}
	money := func(v float64) string { return fmt.Sprintf("Rs %.2f", v) }
	for _, c := range []struct {
		name string
		f    FoodCosts
		want []string // none for nothing missing
		not  string
	}{
		{"no food", FoodCosts{}, nil, ""},
		{"not chosen", FoodCosts{Sales: 100}, []string{"haven't chosen"}, ""},
		{"not chosen, food bought", FoodCosts{Sales: 100, Bought: 80, Unchosen: 1, UnchosenCents: 80}, []string{"1 food purchase (Rs 0.80) isn't", "hadn't chosen", "You haven't chosen"}, ""},
		{"outside", FoodCosts{Sales: 100, Method: outside}, []string{"from Dec 20, 2026", "outside AumKeeper"}, "add"},
		{"all posted", FoodCosts{Sales: 100, Bought: 50, Posted: 50, Method: bought}, nil, ""},
		{"several left out", FoodCosts{Bought: 80, Unchosen: 2, UnchosenCents: 80, Method: bought}, []string{"2 food purchases (Rs 0.80) aren't", "how to add them"}, ""},
		{"nothing bought", FoodCosts{Sales: 100, Method: bought}, []string{"no food purchase is recorded"}, ""},
		// Posted first, then left to the accountant: what is posted is said, so
		// that it isn't recorded a second time outside.
		{"posted, then outside", FoodCosts{Sales: 100, Bought: 451037, Posted: 451037, Method: outside}, []string{"Rs 4510.37 of food cost is already in your books"}, "before food cost"},
		// Left to the accountant, then posted here: never asks to add it.
		{"outside, then posted", FoodCosts{Bought: 30000, Outside: 3, OutsideCents: 30000, Method: bought}, []string{"3 food purchases (Rs 300.00)", "Don't add it here too"}, "Ask your accountant"},
		{"both", FoodCosts{Bought: 600, Posted: 100, Outside: 1, OutsideCents: 200, Unchosen: 1, UnchosenCents: 300, Method: bought},
			[]string{"(Rs 3.00) isn't in them, because you hadn't", "(Rs 2.00) isn't in them, because your accountant", "Rs 1.00 of food cost is already"}, ""},
	} {
		got := c.f.BooksGap(money)
		if len(c.want) == 0 && got != "" || c.not != "" && strings.Contains(got, c.not) {
			t.Errorf("%s: %q", c.name, got)
		}
		for _, want := range c.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q doesn't say %q", c.name, got, want)
			}
		}
	}
}

func TestFoodSpans(t *testing.T) {
	at := func(method string, day int) FoodCostMethod {
		return FoodCostMethod{Method: method, StartsOn: foodDay(day), PayCode: "1110"}
	}
	for _, c := range []struct {
		newestFirst []FoodCostMethod
		want        string
	}{
		{nil, ""},
		{[]FoodCostMethod{at(FoodOutside, 5)}, ""},
		{[]FoodCostMethod{at(FoodWhenBought, 5)}, "Food dated Dec 5, 2026 or later goes"},
		{[]FoodCostMethod{at(FoodOutside, 20), at(FoodWhenBought, 5)}, "Food dated Dec 5, 2026 to Dec 19, 2026 goes"},
		{[]FoodCostMethod{at(FoodWhenBought, 22), at(FoodOutside, 20), at(FoodWhenBought, 19)}, "Food dated Dec 22, 2026 or later, or Dec 19, 2026 goes"},
		{[]FoodCostMethod{at(FoodOutside, 5), at(FoodWhenBought, 5)}, ""}, // changed the same day
		{[]FoodCostMethod{at(FoodOutside, 4), at(FoodWhenBought, 5)}, ""}, // a later choice that began earlier
	} {
		if got := FoodSpanWords(FoodSpans(c.newestFirst)); c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v: %q, want %q", c.newestFirst, got, c.want)
		}
	}
}
