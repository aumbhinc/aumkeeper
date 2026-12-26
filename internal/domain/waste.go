package domain

import (
	"regexp"
	"strconv"
	"strings"
)

// WasteLine is one product's stock taken out as damaged, expired or lost
// in a period (#1117), at the product's cost when each unit was taken out.
type WasteLine struct {
	ProductID int
	Name      string
	SKU       string
	Unit      string
	Units     int   // units taken out in the period
	CostCents int64 // total cost of those units; 0 unless CostKnown
	CostKnown bool
	// Reason says why the cost is unavailable when CostKnown is false.
	Reason string
}

// WasteReport is the damaged, expired or lost stock of a period.
// CostCents is the sum of the lines whose cost is known, to the cent;
// lines whose cost is unavailable are counted in UnknownLines and left out
// of the total, never guessed.
type WasteReport struct {
	Lines        []WasteLine
	Units        int
	CostCents    int64
	UnknownLines int
}

// Why a damaged unit's cost is unavailable.
const (
	WasteNoCost          = "No cost was entered for this product when the stock was taken out."
	WasteCostUnreadable  = "The cost changed after the stock was taken out, and the earlier cost can't be read from the product history."
	WasteSomeCostMissing = "Part of this product's loss has no cost recorded, so its total is not shown."
)

// costChange reads the cost before a change from a product history line:
// a manual edit ("Cost $1,200.00 → $1,250.00") or a delivery's average
// ("Cost $1.00 → $1.10 from a delivery of 48 (average with 12 on hand)").
// An averaged cost is kept to 4 decimals (#578), so a delivery's line can
// show up to two more digits ("Cost $3.3333 → $3.50 from a delivery …").
var costChange = regexp.MustCompile(`^Cost \$([0-9][0-9,]*)\.([0-9]{2})([0-9]{0,2}) → \$`)

// CostBeforeChange returns the cost in cents before the change a product
// history line records, and false when the line is not a cost change or
// can't be read.
func CostBeforeChange(summary string) (int64, bool) {
	m := costChange.FindStringSubmatch(strings.TrimSpace(summary))
	if m == nil {
		return 0, false
	}
	whole, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	if err != nil {
		return 0, false
	}
	frac, _ := strconv.ParseInt(m[2], 10, 64)
	// Digits past the cent round the cost to the cent, half up, as the
	// report rounds a product's current cost.
	extra, _ := strconv.ParseInt((m[3] + "00")[:2], 10, 64)
	return whole*100 + frac + (extra+50)/100, true
}
