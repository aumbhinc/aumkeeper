package render

import "aumkeeper/internal/domain"

// OrderFindView is the order lookup page.
type OrderFindView struct {
	Unavailable bool
	// Query, Status and Channel are echoed back into the form.
	Query   string
	Status  string
	Channel string
	Service string
	// Notice is a gentle message: a filter value that was not applied.
	Notice string
	// Searched is set once a search has been made, so "no matches" can be
	// told apart from an empty form.
	Searched bool
	Error    string
	Rows     []OrderFindRow
}

// OrderFindRow is one order in the lookup results.
type OrderFindRow struct {
	ID       int
	Code     string // ORD-0042
	Customer string
	Date     string
	Status   string
	Channel  string
	Service  string // "Dine-in", "Takeaway" or ""
	Total    string
}

// OrderTimelineView is one order's history.
type OrderTimelineView struct {
	PickupDetails *domain.PickupDetails
	Unavailable   bool
	NotFound      bool
	ID            int
	Code          string
	Customer      string
	Date          string
	Status        string
	Channel       string
	Service       string // "Dine-in", "Takeaway" or ""
	Total         string
	Events        []OrderEventRow
}

// OrderEventRow is one step of the history, in words.
type OrderEventRow struct {
	When   string // "Dec 1, 9:14 AM", or "Time not recorded"
	Timed  bool
	Kind   string
	Title  string
	Detail string
	Actor  string
}
