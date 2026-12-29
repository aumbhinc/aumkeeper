package domain

import (
	"fmt"
	"time"
)

// Product statuses: a product's lifecycle. Only active products can be
// sold; out of stock is not a status but a stock level.
const (
	ProductStatusDraft        = "draft"        // being set up, not for sale yet
	ProductStatusActive       = "active"       // for sale
	ProductStatusInactive     = "inactive"     // paused
	ProductStatusDiscontinued = "discontinued" // no longer stocked; sell what's left elsewhere
	ProductStatusArchived     = "archived"     // kept for history only
)

// ProductStatuses are the statuses in lifecycle order, with labels.
var ProductStatuses = []struct{ Key, Label string }{
	{ProductStatusDraft, "Draft"},
	{ProductStatusActive, "Active"},
	{ProductStatusInactive, "Inactive"},
	{ProductStatusDiscontinued, "Discontinued"},
	{ProductStatusArchived, "Archived"},
}

// ValidProductStatus reports whether s is a known status.
func ValidProductStatus(s string) bool {
	for _, st := range ProductStatuses {
		if st.Key == s {
			return true
		}
	}
	return false
}

// Customer price levels.
const (
	PriceLevelRetail    = "retail"
	PriceLevelWholesale = "wholesale"
)

// Product is a sellable or stockable item in the AumKeeper catalog.
// It is used across:
// - inventory
// - orders and invoices
// - reporting
type Product struct {
	ProductMaster
	ID          int
	WorkspaceID int
	SKU         string
	// Currency is the business's ISO code, read with the product; Price,
	// Cost and the rest are in it.
	Currency string

	// Catalog
	Name        string
	Brand       string
	Description string
	Category    string
	Unit        string // unit of measure, e.g. "each", "kg", "box"

	// Barcodes that scan to this product (its single unit).
	Barcodes []string

	// Pricing, per single unit. WholesalePrice nil means wholesale
	// customers pay Price. Tiers lower the price for larger quantities.
	Price          float64 // selling price
	WholesalePrice *float64
	Cost           float64 // purchase cost
	Tiers          []PriceTier

	// TaxCategoryID is 0 for the business's standard rate, and Tax is then
	// nil; otherwise Tax is how the category taxes it now (#1536).
	TaxCategoryID int
	Tax           *LineTax

	// Packs are other ways to sell it: a 6-pack, a case of 24. They share
	// StockQuantity, which is always counted in single units.
	Packs []Pack

	// Inventory
	StockQuantity int
	ReorderLevel  int
	// MadeToOrder products (a dish cooked when it is ordered) are sold
	// without tracking stock: no stock check, no deduction, no restore,
	// no valuation and no reorder alert. It is the inverse of the
	// products.track_stock column so the zero value stays "tracked".
	MadeToOrder bool
	// SoldOut takes a made-to-order product off sale for now. It means
	// nothing for a tracked product, whose stock says it.
	SoldOut bool
	// NotCounted is set when StockQuantity is 0 only because nobody has
	// counted the product or moved its stock yet: how many there are is
	// unknown. It is read from the records and never saved.
	NotCounted bool
	// CountedZero is set on a new product whose stock was entered as 0, so
	// that 0 is saved as counted. It is only read when adding a product.
	CountedZero bool

	Status string

	// ImageUpdatedAt is when the product's picture was last set; nil when
	// it has none. It also versions the image URL so browsers can cache it.
	ImageUpdatedAt *time.Time

	// RequestKey is the one-time key of the form or import row that adds
	// the product; "" means none (no repeat check). Only used when creating.
	RequestKey string

	// System timestamps
	CreatedAt time.Time
	UpdatedAt time.Time
}

// SellableStock is how many single units can be sold: the stock on hand,
// or effectively no limit for a made-to-order product (#1158) that isn't
// marked sold out.
func (p Product) SellableStock() int {
	if p.MadeToOrder {
		if p.SoldOut {
			return 0
		}
		return MadeToOrderStock
	}
	return p.StockQuantity
}

// MadeToOrderStock stands in for "no limit" wherever a sale page or
// check compares quantities with stock.
const MadeToOrderStock = 1_000_000

// NeedsReorder reports whether stock has fallen to or below the reorder level.
// A reorder level of 0 means reordering is not tracked for this product, and
// stock nobody has counted yet cannot be judged.
func (p Product) NeedsReorder() bool {
	return !p.MadeToOrder && !p.NotCounted && p.ReorderLevel > 0 && p.StockQuantity <= p.ReorderLevel
}

// OutOfStock reports whether there is known to be none left. A product
// nobody has counted yet cannot be sold either, but it is not out of stock.
// A made-to-order product keeps no stock, so it is never out of it; whether
// it is on sale is SoldOut.
func (p Product) OutOfStock() bool { return !p.MadeToOrder && p.StockQuantity <= 0 && !p.NotCounted }

// OnReorderList reports whether the product is on the reorder list: it is
// active and either out of stock or at or below its reorder level. The
// Products page's restock view and Aum's reorder_list tool both use this
// one rule (#648), so chat and page cannot disagree. A product with no
// reorder level (stock not tracked against a level) is listed only when it
// is out of stock. One nobody has counted yet is not listed.
func (p Product) OnReorderList() bool {
	return p.Status == ProductStatusActive && !p.MadeToOrder && (p.NeedsReorder() || p.OutOfStock())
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

// PriceTier lowers the price from MinQty on a line.
type PriceTier struct {
	MinQty int
	Price  float64
}

// Pack is a selling unit made of several of a product's units, such as a
// 6-pack or a case of 24. Selling one takes Units out of stock.
type Pack struct {
	ID             int
	ProductID      int
	Name           string // "6-pack", "Case of 24"
	Units          int    // 2 or more
	Price          float64
	WholesalePrice *float64
	SKU            string
	Barcodes       []string
	Active         bool
	Tiers          []PriceTier
}

// StockMovement is one change to a product's stock.
type StockMovement struct {
	ID        int
	ProductID int
	Change    int // + in, − out
	Balance   int // stock after the change
	Reason    string
	Note      string
	OrderID   int
	OrderCode string
	UserEmail string
	CreatedAt time.Time
}

// Stock change reasons. Sales and cancellations are recorded by orders;
// the rest are entered by people.
const (
	StockOpening    = "opening"
	StockSale       = "sale"
	StockCancelled  = "cancelled"
	StockReceived   = "received"
	StockCounted    = "counted"
	StockDamaged    = "damaged"
	StockReturned   = "returned"
	StockCorrection = "correction"
)

// StockReasons are the reasons a person can give for changing stock, and
// whether each adds (+1), removes (−1) or sets a counted total (0).
var StockReasons = []struct {
	Key, Label string
	Sign       int
}{
	{StockReceived, "Received a delivery", 1},
	{StockCounted, "Counted the shelf", 0},
	{StockDamaged, "Damaged, expired or lost", -1},
	{StockReturned, "Customer return", 1},
	{StockCorrection, "Correction", 0},
}

// StockReasonLabel names a reason for the stock history.
func StockReasonLabel(key string) string {
	switch key {
	case StockOpening:
		return "Starting stock"
	case StockSale:
		return "Sold"
	case StockCancelled:
		return "Order cancelled"
	}
	for _, r := range StockReasons {
		if r.Key == key {
			return r.Label
		}
	}
	return key
}

// ProductEvent is a line in a product's change history.
type ProductEvent struct {
	Summary   string
	UserEmail string
	CreatedAt time.Time
}

// ProductSales is how a product sold over a period (orders not cancelled).
type ProductSales struct {
	Days    int
	Units   int     // in single units, packs counted by their size
	Revenue float64 // after line discounts, before tax
	Orders  int

	// Profit of fulfilled orders in integer cents: the cost recorded on each
	// sale line, less returns. RevenueCents and CostCents are net of returns.
	RevenueCents int64
	CostCents    int64
	ProfitCents  int64
	MissingCost  int // sold or returned lines with no recorded cost; profit is unknown when > 0
}

// SellPrice is what one selling unit (the product, or one of its packs)
// costs on a line: the retail price, or the wholesale price for wholesale
// customers when there is one, or a quantity tier price when it is lower.
// note says why, for the receipt ("Wholesale", "Price for 10+").
func SellPrice(retail float64, wholesale *float64, tiers []PriceTier, level string, qty int) (cents int64, note string) {
	cents = Cents(retail)
	if level == PriceLevelWholesale && wholesale != nil {
		cents, note = Cents(*wholesale), "Wholesale"
	}
	// The lowest tier price the quantity reaches wins, if it beats the
	// price so far.
	for _, t := range tiers {
		if qty >= t.MinQty && Cents(t.Price) < cents {
			cents, note = Cents(t.Price), fmt.Sprintf("Price for %d+", t.MinQty)
		}
	}
	return cents, note
}
