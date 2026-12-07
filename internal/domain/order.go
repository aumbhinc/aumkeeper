package domain

import (
	"fmt"
	"time"
)

// Order statuses. An open order can become fulfilled or cancelled; those
// two are final.
const (
	OrderStatusOpen      = "open"
	OrderStatusFulfilled = "fulfilled"
	OrderStatusCancelled = "cancelled"
)

// Order is a customer's order for one or more products.
type Order struct {
	ID          int
	WorkspaceID int
	Number      int // per workspace, shown as ORD-0001

	CustomerID   int
	CustomerName string // filled in by List

	OrderDate time.Time // date only
	Status    string
	Notes     string
	Total     float64

	Items []OrderItem

	// InvoiceID / InvoiceNumber are set by List when the order has an
	// invoice (0 otherwise).
	InvoiceID     int
	InvoiceNumber int

	CreatedAt time.Time
	UpdatedAt time.Time
}

// OrderItem is one product line. SKU, Name and UnitPrice are copied from
// the product when the order is placed.
type OrderItem struct {
	ProductID int
	SKU       string
	Name      string
	Quantity  int
	UnitPrice float64
	LineTotal float64
}

// Code is the order's display number, e.g. "ORD-0042".
func (o Order) Code() string { return fmt.Sprintf("ORD-%04d", o.Number) }
