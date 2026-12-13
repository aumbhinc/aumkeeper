package render

import "aumkeeper/internal/domain"

type CashDrawerView struct {
	Day           domain.CashDrawer
	Date          string
	DateLabel     string
	PreviousDate  string
	NextDate      string
	Today         string
	Location      string
	Opened        bool
	Closed        bool
	Reviewing     bool
	HasVariance   bool
	ClosedTime    string
	Token         string
	Error         string
	Tenders       []CashDrawerTender
	UnusedTenders []CashDrawerTender
	ShowUnused    bool
	Sources       []CashDrawerSource
	Movements     []CashDrawerMovement
	Opening       string
	OpeningTime   string
	ExpectedCash  string
	OpeningInput  string
	MovementInput string
	MovementNote  string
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
