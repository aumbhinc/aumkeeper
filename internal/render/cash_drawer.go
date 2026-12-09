package render

import "aumkeeper/internal/domain"

type CashDrawerView struct {
	Day           domain.CashDrawer
	Date          string
	Today         string
	Location      string
	Opened        bool
	Closed        bool
	ClosedTime    string
	Token         string
	Error         string
	Tenders       []CashDrawerTender
	Sources       []CashDrawerSource
	Movements     []CashDrawerMovement
	Opening       string
	PaidIn        string
	PaidOut       string
	SubmittedNote string
}

type CashDrawerTender struct {
	Required                                                     bool
	Key, Name, Receipts, Refunds, Expected, Counted, Diff, Input string
}

type CashDrawerSource struct {
	InvoiceID                     int
	Invoice, Kind, Method, Amount string
	ID                            int
}

type CashDrawerMovement struct {
	Kind, Amount, Reason, By, When string
}
