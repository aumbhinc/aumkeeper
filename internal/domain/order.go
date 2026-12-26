package domain

import (
	"fmt"
	"slices"
	"time"
)

// Order statuses. An open order can become fulfilled or cancelled; those
// two are final.
const (
	OrderStatusOpen      = "open"
	OrderStatusFulfilled = "fulfilled"
	OrderStatusCancelled = "cancelled"

	// Where an order came from. Counter covers sales rung up in store.
	OrderChannelCounter      = "counter"
	OrderChannelOnlinePickup = "online_pickup"

	// How a counter order is served (#1154). "" means not stated: retail
	// sales and every order placed before this existed.
	OrderServiceDineIn   = "dine_in"
	OrderServiceTakeaway = "takeaway"
)

// ValidOrderService reports whether s is a service an order may carry:
// dine-in, takeaway, or "" for not stated.
func ValidOrderService(s string) bool {
	return s == "" || s == OrderServiceDineIn || s == OrderServiceTakeaway
}

// OrderServiceLabel is a service in words for staff and receipts, "" when
// the service was not stated.
func OrderServiceLabel(s string) string {
	switch s {
	case OrderServiceDineIn:
		return "Dine-in"
	case OrderServiceTakeaway:
		return "Takeaway"
	}
	return ""
}

// OrderServiceDisplay is how an order's service reads to staff and on
// receipts. An online pickup order keeps service "" in the database (no
// backfill) but is takeaway by nature, so it shows as "Takeaway (online
// pickup)". Display only: nothing here changes tax or pricing.
func OrderServiceDisplay(channel, service string) string {
	if service == "" && channel == OrderChannelOnlinePickup {
		return "Takeaway (online pickup)"
	}
	return OrderServiceLabel(service)
}

// Order is a customer's order for one or more products.
type Order struct {
	ID          int
	WorkspaceID int
	Number      int // per workspace, shown as ORD-0001
	// Currency is the business's ISO code, set when the order is priced.
	Currency string

	CustomerID   int
	CustomerName string // filled in by List

	OrderDate     time.Time // date only
	Status        string
	Notes         string
	Channel       string         // OrderChannelCounter or OrderChannelOnlinePickup
	Service       string         // OrderServiceDineIn, OrderServiceTakeaway or "" (not stated)
	PickupDetails *PickupDetails // public details agreed at checkout
	PickupSlot    *PickupSlot    // the pickup time the customer chose, if the store schedules pickup (#531)

	// Money. Total = Subtotal − Discount + Tax, or Subtotal − Discount
	// with Tax inside it when TaxInclusive. Net sales are Total − Tax
	// either way; never work them out from Subtotal. Subtotal is the sum of the
	// items' line totals (after their own discounts). See PriceSale.
	Subtotal float64
	Discount float64 // money off the whole order, TaxRemoved included
	// TaxRemoved is the part of Discount that is tax taken out of the price
	// of a sale with no tax (#1535). GivenDiscount is the rest.
	TaxRemoved float64
	// TaxRate is in percent, copied from the workspace when placed: the one
	// rate of every line, or the standard rate when they differ.
	TaxRate float64
	Tax     float64
	Total   float64
	TaxName string // what the tax was called when placed: "Sales tax", "VAT"
	// SellerTaxNumber is the business's tax registration number to print
	// (filled in by Get): as issued on the order's invoice, else the
	// current one.
	SellerTaxNumber string
	// TaxInclusive is whether the prices included the tax when placed.
	TaxInclusive bool

	// Set when placing an order; not stored as such.
	WalkIn        bool     // sell to the workspace's walk-in customer
	OrderDiscount Discount // as typed; becomes Discount
	TaxExempt     bool     // no sales tax on this order
	// ClientToken is a one-time key from the order page: a second submit
	// with the same token does not place the order again.
	ClientToken string
	// Fixed is set when the order's prices, discount, tax and total were
	// agreed before it came here; nil prices it from the catalog.
	Fixed *FixedSale

	// CreatedBy is who placed it (for the stock history); not stored.
	CreatedBy User

	// Payments are the payments on the order's invoice (filled in by Get).
	Payments []InvoicePayment

	Items     []OrderItem
	Reversals []SaleReversal

	// InvoiceID / InvoiceNumber are set by List when the order has an
	// invoice (0 otherwise).
	InvoiceID     int
	InvoiceNumber int
	// InvoiceVoid: that invoice was voided. SalePosted: the order was charged
	// at the till, so its payments are in the sale's journal and can only be
	// refunded or voided with it. Both are filled in by Get.
	InvoiceVoid bool
	SalePosted  bool

	CreatedAt time.Time
	UpdatedAt time.Time
}

// OrderItem is one product line. SKU, Name and UnitPrice are copied from
// the product when the order is placed.
type OrderItem struct {
	ID        int
	Reversed  int
	ProductID int
	SKU       string
	Name      string
	Quantity  int
	UnitPrice float64
	Discount  float64 // money off this line
	LineTotal float64 // UnitPrice × Quantity − Discount

	// Sold is how the line was taxed and its share of the order's net sales
	// and tax, as kept when it was sold; Taxed is false for a line from
	// before that (#1536). See Order.TaxByRate.
	Sold TaxedLine

	// LineDiscount is the discount as typed when placing the order.
	LineDiscount Discount

	// PackID is the pack sold (0 for the product's single unit); one line
	// takes Quantity × PackUnits out of stock. PriceNote says why the price
	// was what it was ("Wholesale", "Price for 10+").
	PackID    int
	PackUnits int
	PackName  string
	PriceNote string

	// Choices are the IDs of the choices picked for the line (#1555), as a
	// cart or form sends them; the server checks and prices them. Picked is
	// what was sold, kept on the line: UnitPrice includes their prices.
	Choices []int
	Picked  []PickedChoice
}

// StockUnits is how many single units the line takes out of stock.
func (it OrderItem) StockUnits() int {
	if it.PackUnits > 1 {
		return it.Quantity * it.PackUnits
	}
	return it.Quantity
}

// ItemDiscounts is the sum of the order's line discounts.
func (o Order) ItemDiscounts() float64 {
	var c int64
	for _, it := range o.Items {
		c += Cents(it.Discount)
	}
	return Dollars(c)
}

// GivenDiscount is the money the business chose to take off the whole order:
// Discount without the tax that was removed.
func (o Order) GivenDiscount() float64 {
	return Dollars(Cents(o.Discount) - Cents(o.TaxRemoved))
}

// TaxByRate is the order's net sales and tax by how each line was taxed,
// highest rate first. An order from before lines kept their own is all at
// its single rate.
func (o Order) TaxByRate() []TaxAmount {
	var out []TaxAmount
	for _, it := range o.Items {
		if !it.Sold.Taxed {
			out = nil
			break
		}
		out = append(out, TaxAmount{LineTax: it.Sold.LineTax, Net: it.Sold.Net, TaxCents: it.Sold.TaxCents})
	}
	if out == nil {
		tax := Cents(o.Tax)
		return []TaxAmount{{LineTax: LineTax{Kind: TaxTaxable, Rate: o.TaxRate}, Net: Cents(o.Total) - tax, TaxCents: tax}}
	}
	return SumTax(out)
}

// HasTaxCategories reports whether any line was sold in a tax category, so
// the tax is worth showing rate by rate.
func (o Order) HasTaxCategories() bool {
	return slices.ContainsFunc(o.Items, func(it OrderItem) bool { return it.Sold.Category != "" })
}

// Paid is the sum of the order's payments.
func (o Order) Paid() float64 {
	var c int64
	for _, p := range o.Payments {
		c += Cents(p.Amount)
	}
	return Dollars(c)
}

// Code is the order's display number, e.g. "ORD-0042".
func (o Order) Code() string { return fmt.Sprintf("ORD-%04d", o.Number) }
