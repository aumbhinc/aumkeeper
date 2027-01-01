package render

import "strconv"

// PurchasingView is the purchasing pages (#538): the overview when Order is
// nil (reorder list, orders, suppliers, new order and supplier forms),
// otherwise one order with its delivery, bill and payment forms.
type PurchasingView struct {
	ReorderUnavailable   bool
	OrdersUnavailable    bool
	SuppliersUnavailable bool
	BalancesUnavailable  bool

	Notice, Error string
	Token         string // one-time key: the new order form's, or the forms' on an order's page
	ReorderToken  string // the reorder list's own one-time key
	Reorder       []ReorderRow
	NotCounted    int // active products not counted yet, so not suggested
	Orders        []PurchaseOrderRow
	Suppliers     []SupplierRow
	Products      []PurchaseProductOption
	NewOrder      PurchaseOrderForm // the new order form, empty or as typed
	Order         *PurchaseOrderDetail
	// ScanInvoice offers the link to Aum's Invoice photo: only when Aum is
	// running and this person may use it (#1730).
	ScanInvoice bool
	// NewSupplier is what was typed when adding a supplier was refused.
	NewSupplier *SupplierForm
	// ProductsInAll counts the active products when there are more than
	// Products lists, otherwise 0.
	ProductsInAll int
	// TypeProducts has products typed although ProductsInAll couldn't be read.
	TypeProducts bool
	// ErrorOrderID and ErrorOrder link the order that Error is about, if any.
	ErrorOrderID int64
	ErrorOrder   string // PO-0001
}

// PurchaseOrderForm is the new order form.
type PurchaseOrderForm struct {
	Open     bool   // it was sent and refused: show it with what was typed
	Supplier string // the chosen supplier's ID
	Note     string
	Lines    []PurchaseOrderFormLine
}

// PurchaseOrderFormLine is one row of the form, as typed: Product is the ID
// chosen from the list, Item the text typed when the catalog is too large to
// list (see TypedProducts).
type PurchaseOrderFormLine struct {
	Product, Item, Units, CaseUnits, Cost string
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
	Outstanding int    // stock units still expected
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
	Typed    string // "Item WIDGET (WIDGET)", as a product is typed
}

// TypedProducts reports a catalog too large for a list to choose from: the
// new order form then has products typed, with the first ones suggested
// (#1395).
func (v PurchasingView) TypedProducts() bool {
	return v.TypeProducts || v.ProductsInAll > len(v.Products)
}

// AllProducts and ListedProducts are ProductsInAll and how many are listed,
// written with thousands apart: "10,000" and "2,000".
func (v PurchasingView) AllProducts() string    { return groupThousands(v.ProductsInAll) }
func (v PurchasingView) ListedProducts() string { return groupThousands(len(v.Products)) }

func groupThousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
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

// PurchaseLineRow is one line of an order, in the unit it was ordered in:
// cases, at the cost of a case, when CaseOf is set.
type PurchaseLineRow struct {
	LineID                                    int64
	Name, SKU                                 string
	Ordered, Received, Cancelled, Outstanding int
	UnitCost                                  string
	Entered                                   string // typed delivery count kept after an error
	// CaseOf is the case size and StockUnits what the ordered cases hold; 0
	// on a line of single units.
	CaseOf, StockUnits int
}

// Count is n of the line, as the page shows it: "2 cases", or just "2" for
// single units.
func (l PurchaseLineRow) Count(n int) string {
	switch {
	case l.CaseOf == 0:
		return strconv.Itoa(n)
	case n == 1:
		return "1 case"
	}
	return strconv.Itoa(n) + " cases"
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
