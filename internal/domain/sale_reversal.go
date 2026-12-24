package domain

import "time"

const (
	SaleRefund = "refund"
	SaleVoid   = "void"
)

type SaleReversal struct {
	ID           int
	Token        string
	Kind         string
	Date         time.Time
	Reason       string
	NetCents     int64
	TaxCents     int64
	Items        map[int]ReturnItem
	Tenders      []ReversalTender
	Quote        bool
	Confirmation string
	// Lines lists what a recorded reversal returned, read back with the
	// order so the receipt can show which items went back to stock (#447).
	Lines []ReversalLine
}

// ReversalLine is one returned item of a recorded reversal.
type ReversalLine struct {
	ProductID int
	Name      string
	Quantity  int
	Restocked bool
	// A made-to-order dish has no stock to go back to; NotMade means its
	// food cost was given back instead.
	MadeToOrder, NotMade bool
}

type ReturnItem struct {
	Quantity int
	Restock  bool
	// NotMade is for a made-to-order dish, which has no stock to go back to:
	// its food was never used, or the refund only corrects how the sale was
	// recorded, so its estimated cost is given back too.
	NotMade bool
}

// ReversalTender records money returned through an original payment method.
type ReversalTender struct {
	PaymentID int
	Method    string
	Cents     int64
}
