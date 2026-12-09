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
}

type ReturnItem struct {
	Quantity int
	Restock  bool
}

// ReversalTender records money returned through an original payment method.
type ReversalTender struct {
	PaymentID int
	Method    string
	Cents     int64
}
