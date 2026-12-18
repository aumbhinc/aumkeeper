package render

// PickupReviewView is the staff page that lists online pickup orders whose
// stock, payment and stage records disagree (#527). It is read-only.
type PickupReviewView struct {
	Rows      []PickupReviewRow
	Truncated bool
	Days      int
	Error     string
}

// PickupReviewRow is one finding for one order.
type PickupReviewRow struct {
	OrderID, InvoiceID int
	Code               string // ORD-0001
	Placed             string
	Problem, Next      string // what disagrees, and what staff should check
}
