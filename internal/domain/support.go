package domain

import "time"

// Support case kinds, statuses and history entries (#460).
const (
	SupportQuestion  = "question"
	SupportComplaint = "complaint"
	SupportReturn    = "return"
	SupportWarranty  = "warranty"

	SupportOpen     = "open"
	SupportWaiting  = "waiting" // waiting on the customer
	SupportResolved = "resolved"

	SupportNoteMax    = 2000
	SupportSubjectMax = 200
)

// SupportKinds is every kind a case can have, in the order shown.
var SupportKinds = []string{SupportQuestion, SupportComplaint, SupportReturn, SupportWarranty}

// ValidSupportKind reports whether k is a case kind.
func ValidSupportKind(k string) bool {
	for _, v := range SupportKinds {
		if v == k {
			return true
		}
	}
	return false
}

// SupportCase is one customer complaint, question, return or warranty
// claim. It records what happened; it never changes an order, payment,
// ledger or stock row.
type SupportCase struct {
	ID, WorkspaceID int
	// CustomerID is 0 when the customer was deleted; CustomerName is kept.
	CustomerID   int
	CustomerName string
	// OrderID is the sale the case is about (0 when none), OrderNumber its
	// number for display as ORD-0001.
	OrderID, OrderNumber int
	Kind, Subject        string
	Details              string
	Status               string
	AssigneeID           int
	AssigneeName         string
	// Due is midnight UTC carrying a calendar date.
	Due                *time.Time
	Resolution         string
	ResolvedAt         *time.Time
	ResolvedByName     string
	ReopenedCount      int
	ReopenedAt         *time.Time
	OpenedByName       string
	CreatedAt, Updated time.Time
}

// OrderCode is the sale's receipt number, or "" when the case has none.
func (c SupportCase) OrderCode() string {
	if c.OrderNumber == 0 {
		return ""
	}
	return Order{Number: c.OrderNumber}.Code()
}

// IsOpen reports whether the case still needs work (open or waiting).
func (c SupportCase) IsOpen() bool { return c.Status != SupportResolved }

// SupportEvent is one entry in a case's history. Notes are events of kind
// "note"; they are private to the shop's staff.
type SupportEvent struct {
	ID        int
	Kind      string
	Body      string
	ActorName string
	CreatedAt time.Time
}

// SupportPerson is someone a case can be assigned to.
type SupportPerson struct {
	UserID int
	Name   string
}
