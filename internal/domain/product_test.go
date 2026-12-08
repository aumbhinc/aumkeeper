package domain

import "testing"

func TestSellPrice(t *testing.T) {
	w := 10.5
	tiers := []PriceTier{{MinQty: 10, Price: 11}, {MinQty: 24, Price: 10}, {MinQty: 5, Price: 11.5}}
	cases := []struct {
		level     string
		wholesale *float64
		qty       int
		want      int64
		note      string
	}{
		{PriceLevelRetail, &w, 1, 1299, ""},
		{PriceLevelRetail, &w, 5, 1150, "Price for 5+"},
		{PriceLevelRetail, &w, 12, 1100, "Price for 10+"},
		{PriceLevelRetail, &w, 30, 1000, "Price for 24+"},
		{PriceLevelWholesale, &w, 1, 1050, "Wholesale"},
		{PriceLevelWholesale, &w, 12, 1050, "Wholesale"}, // tier isn't lower
		{PriceLevelWholesale, &w, 24, 1000, "Price for 24+"},
		{PriceLevelWholesale, nil, 1, 1299, ""}, // no wholesale price set
	}
	for _, c := range cases {
		got, note := SellPrice(12.99, c.wholesale, tiers, c.level, c.qty)
		if got != c.want || note != c.note {
			t.Errorf("%s ×%d: got %d %q, want %d %q", c.level, c.qty, got, note, c.want, c.note)
		}
	}
	if tiers[0].MinQty != 10 || tiers[1].Price != 10 {
		t.Error("SellPrice must not change the tiers")
	}
}

func TestStockUnits(t *testing.T) {
	if n := (OrderItem{Quantity: 3, PackUnits: 24}).StockUnits(); n != 72 {
		t.Errorf("3 cases of 24: %d", n)
	}
	if n := (OrderItem{Quantity: 3}).StockUnits(); n != 3 {
		t.Errorf("3 singles: %d", n)
	}
}
