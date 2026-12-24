package render

// PurchasingView is the purchasing pages (#538): the overview when Order is
// nil (reorder list, orders, suppliers, new order and supplier forms),
// otherwise one order with its delivery, bill and payment forms.
type PurchasingView struct {
	Notice, Error string
	Token         string // one-time key for the form on the page
	Reorder       []ReorderRow
	Orders        []PurchaseOrderRow
	Suppliers     []SupplierRow
	Products      []PurchaseProductOption
	LineSlots     []int // empty line rows on the new order form
	// ByCode: there are too many products to list, so each line of a new
	// order takes a SKU or barcode. CodeLines is what was typed.
	ByCode    bool
	CodeLines []PurchaseCodeLine
	Order     *PurchaseOrderDetail
}

// ReorderRow is a product at or under its reorder level.
type ReorderRow struct {
	ProductID      int
	Name, SKU      string
	Stock, Level   int
	OnOrder, Units int
	UnitCost       string // "3.00"
}

// PurchaseOrderRow is an order in the overview list.
type PurchaseOrderRow struct {
	ID          int64
	Label       string // PO-0001
	Supplier    string
	Status      string // "Draft", "Sent", ...
	StatusClass string
	Total       string // "$30.00"
	Outstanding int
	Created     string
}

// SupplierRow is a supplier with its balance.
type SupplierRow struct {
	ID                int64
	Name, Terms       string
	OnOrder, Unbilled string
	Owed              string
	OwesSomething     bool
}

// PurchaseProductOption is a product the new order form can name.
type PurchaseProductOption struct {
	ID       int
	Label    string // "Item WIDGET (WIDGET) · 3 on hand"
	UnitCost string
}

// PurchaseOrderDetail is one order.
type PurchaseOrderDetail struct {
	ID          int64
	Label       string
	Supplier    string
	Status      string
	StatusClass string
	Note        string
	Created     string
	Lines       []PurchaseLineRow
	Total       string
	// What the order allows next.
	CanApprove, CanSend, CanCancel, CanReceive, CanBill bool
	Outstanding                                         int
	// Reconciliation.
	Received, Billed, Unbilled string
	BilledAhead                bool
	Bills                      []PurchaseBillRow
	PayAccounts                []PayAccountOption
	// SuggestedBill is received less billed, prefilled on the bill form.
	SuggestedBill string
}

// PurchaseLineRow is one line of an order.
type PurchaseLineRow struct {
	LineID                                    int64
	Name, SKU                                 string
	Ordered, Received, Cancelled, Outstanding int
	UnitCost                                  string
	Entered                                   string // typed delivery units kept after an error
}

// PurchaseBillRow is a supplier bill on the order.
type PurchaseBillRow struct {
	ID         int64
	InvoiceRef string
	BilledOn   string
	Amount     string
	Paid, Owed string
	OwedValue  string // "20.00", prefilled on the payment form
	Open       bool
	Ahead      string // part billed before it arrived, "" if none
}

// PayAccountOption is an account a supplier can be paid from.
type PayAccountOption struct {
	ID   int64
	Name string
}

// PurchaseCodeLine is a line of the new order form of a large catalog.
type PurchaseCodeLine struct{ Code, Units, Cost string }
