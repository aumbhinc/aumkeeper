package handlers

import "testing"

// TestShopIcon: a product without a photo gets a drawing by its category,
// then by its name; the kitchen's food words still work; anything else is a
// plain bag (#1729).
func TestShopIcon(t *testing.T) {
	for _, c := range []struct{ category, name, want string }{
		{"Soda", "Coke Classic 20 Oz", "bottle"},
		{"Juices", "", "bottle"},
		{"Fountain Dr", "", "cup"},
		{"Hot Drink", "Coffee Small", "cup"},
		{"Snacks", "", "snack"},
		{"Candy", "LaffyTaffy 10g", "candy"},
		{"Ice Cream", "", "icecream"},
		{"FRozen ICE", "", "ice"},
		{"Ice", "ICE BAG 10 lb", "ice"},
		{"Dairy", "Hiland Milk", "dairy"},
		{"High Grocery", "", "basket"},
		{"Low Grocery", "", "basket"},
		{"Merchandise", "", "tag"},
		{"Non-EBT", "", "bag"},
		{"", "Hiland Milk", "dairy"},
		{"", "Watermelon", "bag"}, // whole words only: not "water"
		{"Hot food", "8 pc wings", "chicken"},
		{"", "", "bag"},
	} {
		if got := shopIcon(c.category, c.name); got != c.want {
			t.Errorf("shopIcon(%q, %q) = %q, want %q", c.category, c.name, got, c.want)
		}
	}
}
