package render

type PickupQueueView struct {
	Active, Recent []PickupQueueRow
	Error, Notice  string
}

type PickupQueueRow struct {
	ID, InvoiceID, TaskID                      int
	Code, Customer, Due, Stage, Status, Notice string
	PreparingAt, ReadyAt, CollectedAt          string
	NextAction, NextLabel                      string
	CanNotify, CanResend, Outstanding          bool
}
