package domain

import "time"

// Stock count statuses (#432).
const (
	CountDraft     = "draft"
	CountPosted    = "posted"
	CountDiscarded = "discarded"
)

// Choices for a product whose stock moved after it was counted.
const (
	// CountKeepChanges applies only the counting difference, so sales and
	// deliveries after the count still count.
	CountKeepChanges = "keep"
	// CountExact sets stock to exactly what was counted.
	CountExact = "exact"
)

// StockCount is a physical shelf count of some products.
type StockCount struct {
	ID           int
	Status       string
	Note         string
	CreatedEmail string
	CreatedAt    time.Time
	PostedEmail  string
	PostedAt     *time.Time
	Lines        []StockCountLine
}

// StockCountLine is one product's count. Expected is the stock when it was
// counted. MovedSince is the net stock change recorded after that and
// MovesSince how many movements made it (a sale and a delivery can cancel
// out). CountedSince is set when another count was posted for the product
// in between, so the same shelf is never adjusted twice.
type StockCountLine struct {
	ProductID     int
	Name, SKU     string
	Unit          string
	Expected      int
	Counted       int
	CountedAt     time.Time
	Current       int
	MovedSince    int
	MovesSince    int
	CountedSince  bool
	AppliedChange *int
}

// Variance is counted minus expected: + found, − missing.
func (l StockCountLine) Variance() int { return l.Counted - l.Expected }

// Changed reports whether stock moved after the product was counted.
func (l StockCountLine) Changed() bool { return l.MovesSince > 0 }
