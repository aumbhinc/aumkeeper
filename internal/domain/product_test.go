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

// The reorder list's one rule (#648): active, and out of stock or at or
// below the level; no level means listed only when out of stock.
func TestProductOnReorderList(t *testing.T) {
	for _, c := range []struct {
		name   string
		status string
		stock  int
		level  int
		want   bool
	}{
		{"below level", ProductStatusActive, 2, 6, true},
		{"at level", ProductStatusActive, 5, 5, true},
		{"above level", ProductStatusActive, 6, 5, false},
		{"out of stock with a level", ProductStatusActive, 0, 4, true},
		{"out of stock, no level", ProductStatusActive, 0, 0, true},
		{"stock, no level", ProductStatusActive, 12, 0, false},
		{"paused and out", ProductStatusInactive, 0, 5, false},
	} {
		if got := (Product{Status: c.status, StockQuantity: c.stock, ReorderLevel: c.level}).OnReorderList(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// Nobody has counted it, so its 0 says nothing (#1650).
	blank := Product{Status: ProductStatusActive, ReorderLevel: 5, NotCounted: true}
	if blank.OutOfStock() || blank.NeedsReorder() || blank.OnReorderList() {
		t.Error("a product nobody has counted yet is called out of stock")
	}
	if !(Product{}).OutOfStock() {
		t.Error("a counted 0 is out of stock")
	}
}
