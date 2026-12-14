package render

import "aumkeeper/internal/domain"

type PickupQueueView struct {
	Active, Recent []PickupQueueRow
	Error, Notice  string
}

type PickupQueueRow struct {
	Details                                    *domain.PickupDetails
	CheckoutEmail                              string
	ID, InvoiceID, TaskID                      int
	Code, Customer, Due, Stage, Status, Notice string
	PreparingAt, ReadyAt, CollectedAt          string
	NextAction, NextLabel                      string
	CanNotify, CanResend, Outstanding          bool
}
