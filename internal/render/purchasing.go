package render

// PurchasingView is the purchasing pages (#538): the overview when Order is
// nil (reorder list, orders, suppliers, new order and supplier forms),
// otherwise one order with its delivery, bill and payment forms.
type PurchasingView struct {
	Notice, Error string
	Token         string // one-time key for the form on the page
	Reorder       []ReorderRow
	NotCounted    int // active products not counted yet, so not suggested
	Orders        []PurchaseOrderRow
	Suppliers     []SupplierRow
	Products      []PurchaseProductOption
	LineSlots     []int // empty line rows on the new order form
	Order         *PurchaseOrderDetail
	// ScanInvoice offers the link to Aum's Invoice photo: only when Aum is
	// running and this person may use it (#1730).
	ScanInvoice bool
	// NewSupplier is what was typed when adding a supplier was refused.
	NewSupplier *SupplierForm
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
	// BillTax is the bill form's tax part (#1538), nil while the business
	// hasn't said how tax on purchases is treated.
	BillTax *BillTaxForm
	// CostsLookWrong warns that the order's costs seem to have been typed
	// with tax where they should have none, or the other way round.
	CostsLookWrong string
}

// BillTaxForm asks for the tax on a supplier's bill. Treatment goes back
// with the form, so a bill is only posted the way the page said. The other
// fields hold what was typed when the bill was refused.
type BillTaxForm struct {
	Treatment, Effect, Hint string
	Tax, Invoice            string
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
	Tax        string // "VAT Rs 13.00, claimed back", "" if none was entered
}

// PayAccountOption is an account a supplier can be paid from.
type PayAccountOption struct {
	ID   int64
	Name string
}
