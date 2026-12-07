package domain

import "time"

// Product statuses.
const (
	ProductStatusActive   = "active"
	ProductStatusInactive = "inactive"
)

// Product is a sellable or stockable item in the AumKeeper catalog.
// It is used across:
// - inventory
// - orders and invoices
// - reporting
type Product struct {
	ID          int
	WorkspaceID int
	SKU         string

	// Catalog
	Name        string
	Description string
	Category    string
	Unit        string // unit of measure, e.g. "each", "kg", "box"

	// Pricing
	Price float64 // selling price
	Cost  float64 // purchase cost

	// Inventory
	StockQuantity int
	ReorderLevel  int

	Status string

	// System timestamps
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NeedsReorder reports whether stock has fallen to or below the reorder level.
// A reorder level of 0 means reordering is not tracked for this product.
func (p Product) NeedsReorder() bool {
	return p.ReorderLevel > 0 && p.StockQuantity <= p.ReorderLevel
}
