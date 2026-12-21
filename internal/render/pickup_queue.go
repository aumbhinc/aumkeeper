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
	// Unattended is true when a new order has waited past the escalation threshold (#529).
	Unattended bool
	// Version and Event go back with every action: the version the page
	// showed, and a stable ID for this submit (#524).
	Version              int
	Event                string
	EstimateAt, Declined string
	CanAccept            bool
	CanNoShow            bool   // ready, and the grace period has ended (#530)
	UnpaidHandoff        string // the balance handed over unpaid, if any
	// CanTakePayment shows "Paid, hand over" on a ready order with money
	// owed: the counter records the payment and the handoff in one step (#1262).
	CanTakePayment bool
}
