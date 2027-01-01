package domain

// MaxDishIngredients is the most ingredients one dish can list.
const MaxDishIngredients = 30

// MaxIngredientUnits is the most of one ingredient a dish can use.
const MaxIngredientUnits = 1000

// DishIngredient is a tracked product that a made-to-order dish uses, or
// one that could be added (Units 0) (#1529).
type DishIngredient struct {
	ProductID int
	SKU       string
	Name      string
	Unit      string
	Units     int // stock units one dish uses
	Stock     int
	CostCents int64 // recorded cost of one unit, 0 when none
	// Usable is false when the product was archived or its stock is no
	// longer tracked, so a sale takes none of it.
	Usable bool
	// Uncounted is how many units recent sales used beyond what stock held.
	Uncounted int
}
