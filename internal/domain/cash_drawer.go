package domain

import "time"

type CashDrawer struct {
	Date         time.Time
	OpenedAt     time.Time
	OpenedBy     string
	ClosedAt     time.Time
	ClosedBy     string
	OpeningCents int64
	CashPaidIn   int64
	CashPaidOut  int64
	Tenders      []DrawerTender
	Sources      []DrawerSource
	Movements    []DrawerMovement
	Review       string
	Note         string
}

type DrawerTender struct {
	Method   string
	Receipts int64
	Refunds  int64
	Expected int64
	Counted  int64
}

type DrawerSource struct {
	PaymentID  int
	ReversalID int
	InvoiceID  int
	Number     int
	Method     string
	Cents      int64 // positive receipt or negative reversal
}

type DrawerMovement struct {
	ID         int
	Kind       string
	Cents      int64
	Reason     string
	RecordedAt time.Time
	RecordedBy string
}

type DrawerAction struct {
	Kind    string
	Token   string
	Cents   int64
	Note    string
	Review  string
	Counted map[string]int64
}
