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
	PickupTime                                 string // what the customer booked, on an open order (#531)
	NoShowFrom                                 string // when a ready order can be marked a no-show, until then (#530)
	CanNotify, CanResend, Outstanding          bool
	// Unattended is true when a new order has waited past the escalation threshold (#529).
	Unattended bool
	// Version and Event go back with every action: the version the page
	// showed, and a stable ID for this submit (#524).
	Version              int
	Event                string
	EstimateAt, Declined string
	CancelsAt            string // when it is cancelled by itself, "" if it isn't (#1556)
	CanAccept            bool
	CanNoShow            bool   // ready, and the grace period has ended (#530)
	UnpaidHandoff        string // the balance handed over unpaid, if any
	// DueCents is the balance the page shows; "Paid, hand over" sends it
	// back so a payment is taken only for that amount (#1262).
	DueCents int64
	// Items is what to make or pack.
	Items []string
	// Note is what the customer asked for.
	Note string
	// ReadyIn is the minutes the accept form offers until ready, and
	// ReadyHint says where a suggestion came from: the longest usual
	// preparation time among the order's lines (#1555). Staff can change it.
	ReadyIn   int
	ReadyHint string
}
