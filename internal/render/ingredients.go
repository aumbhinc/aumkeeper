package render

// IngredientsView is the page that lists what a made-to-order dish uses.
type IngredientsView struct {
	DishID  int
	Dish    string
	Error   string
	Stocked bool // the product is now sold from its own stock
	Saved   bool
	Search  string
	Used    []IngredientRow
	Matches []IngredientRow
	// Cost is one dish at today's recorded costs; HasCost is false when an
	// ingredient has none.
	Cost    float64
	HasCost bool
}

// IngredientRow is one product a dish uses or could use.
type IngredientRow struct {
	ID        int
	Name, SKU string
	Unit      string
	Units     int
	Stock     int
	Cost      float64
	Usable    bool
	Uncounted int
	Tiny      bool // a unit so cheap that a cost in cents is not exact
}
