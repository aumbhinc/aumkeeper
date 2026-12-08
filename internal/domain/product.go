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

	// ImageUpdatedAt is when the product's picture was last set; nil when
	// it has none. It also versions the image URL so browsers can cache it.
	ImageUpdatedAt *time.Time

	// System timestamps
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NeedsReorder reports whether stock has fallen to or below the reorder level.
// A reorder level of 0 means reordering is not tracked for this product.
func (p Product) NeedsReorder() bool {
	return p.ReorderLevel > 0 && p.StockQuantity <= p.ReorderLevel
}

// ProductImage is a product's picture.
type ProductImage struct {
	ProductID   int
	WorkspaceID int
	ContentType string // image/jpeg, image/png, image/gif or image/webp
	Data        []byte
	Width       int
	Height      int
	UpdatedAt   time.Time
	// Thumb is a small JPEG of the picture (nil until made).
	Thumb []byte
}
