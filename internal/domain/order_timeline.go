package domain

import "time"

// OrderSearch looks up orders. A set Number, Date or Text matches any of
// them (receipt number, order date or customer name); Status, Channel and
// Service narrow the result. With no Number, Date or Text, the list is
// narrowed by those filters alone.
type OrderSearch struct {
	Number  int    // receipt number: ORD-0042 is 42
	Date    string // order date, YYYY-MM-DD
	Text    string // part of the customer's name
	Status  string
	Channel string
	Service string // OrderServiceDineIn or OrderServiceTakeaway; "" for any
}

// Order timeline event kinds.
const (
	OrderEventSale     = "sale"
	OrderEventPayment  = "payment"
	OrderEventStock    = "stock"
	OrderEventReversal = "reversal"
	OrderEventStatus   = "status"
	OrderEventMissing  = "missing"
)

// OrderEvent is one step in an order's history. An event with Timed false
// is history that was not recorded, such as when an order was fulfilled
// before status changes were logged.
type OrderEvent struct {
	At     time.Time
	Timed  bool
	Kind   string
	Title  string
	Detail string
	Actor  string // email of who did it, when recorded
}
