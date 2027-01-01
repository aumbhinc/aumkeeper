package domain

import "time"

// Stock count statuses (#432).
const (
	CountDraft     = "draft"
	CountPosted    = "posted"
	CountDiscarded = "discarded"
)

// What a count does to stock (#1747).
const (
	CountShelf      = "count"      // stock becomes what was counted
	CountAdjustment = "adjustment" // each line adds or takes away
	CountUndo       = "undo"       // puts back what a posted one changed
)

// Choices for a product whose stock moved after it was counted.
const (
	// CountKeepChanges applies only the counting difference, so sales and
	// deliveries after the count still count.
	CountKeepChanges = "keep"
	// CountExact sets stock to exactly what was counted.
	CountExact = "exact"
	// CountAfterNear says that what moved about when it was counted (Near) is
	// in the count already. Changes after that still count.
	CountAfterNear = "after"
	// CountLeave leaves the product out of the count, with its stock as it
	// is: some of what moved can be in the count and some not.
	CountLeave = "leave"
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

	Kind     string // CountShelf, CountAdjustment or CountUndo
	Source   string // the file's name, or ""
	LeftOut  CountLeftOut
	Undoes   int // the count this one undid, or 0
	UndoneBy int // the count that undid this one, or 0
}

// CountLeftOut is what a file held that is not in the count.
type CountLeftOut struct {
	Blank   int            `json:"blank,omitempty"`  // products without a number: not counted, never 0
	Hidden  int            `json:"hidden,omitempty"` // rows hidden or filtered out in Excel
	Unused  []string       `json:"unused,omitempty"` // columns and sheets that were not read
	Notes   []string       `json:"notes,omitempty"`  // what was read in a way worth checking
	Rows    []CountProblem `json:"rows,omitempty"`   // lines to look at
	Unknown int            `json:"unknown,omitempty"`
}

// CountProblem is one line of a file that was not counted, and why. Line is
// 0 for a product left out later.
type CountProblem struct {
	Line   int    `json:"line,omitempty"`
	Code   string `json:"code,omitempty"`
	Name   string `json:"name,omitempty"`
	Number string `json:"number,omitempty"` // as written
	Why    string `json:"why"`
}

// CountProduct is a product as a counted file is matched to it.
type CountProduct struct {
	ID         int
	Name, SKU  string
	Unit       string
	Category   string
	Active     bool
	Stock      int
	NotCounted bool
	// MadeToOrder products keep no stock, so there is nothing to count.
	MadeToOrder bool
	LastMove    int64 // the newest movement that Stock has in it
	Codes       []CountCode
	Packs       []CountPack
}

// CountCode is a barcode, or a pack's own SKU. PackID is 0 for one unit.
type CountCode struct {
	Code   string
	PackID int
	// SKU means the code is another SKU of the product, not a barcode.
	SKU bool
}

// CountPack is a pack in use, such as a case of 24.
type CountPack struct {
	ID    int
	Name  string
	Units int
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
	Cost          float64 // recorded cost of one unit now, 0 when unknown
	MadeToOrder   bool    // keeps no stock now, so nothing is changed (#1158)
	LastMove      int64   // the product's newest stock movement when this was read
	NearMoves     int     // of MovesSince, those just before the time the owner says it was counted
	NearMoved     int     // what they changed: only the owner knows whether the count has it
}

// Variance is counted minus expected: + found, − missing.
func (l StockCountLine) Variance() int { return l.Counted - l.Expected }

// Changed reports whether stock moved after the product was counted.
func (l StockCountLine) Changed() bool { return l.MovesSince > 0 }

// UndoLine is what undoing a count does to one product. Left says why it is
// left alone, and is "" when Change is put back.
type UndoLine struct {
	ProductID int
	Name, SKU string
	Current   int
	Change    int
	Left      string
}
