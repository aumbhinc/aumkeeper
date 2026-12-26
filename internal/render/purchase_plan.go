package render

// PurchasePlanView is what to order now, how many and from whom
// (/purchasing/plan).
type PurchasePlanView struct {
	Error     string
	Token     string // one-time key
	Lines     []PurchasePlanLine
	More      int           // products that come after these
	Suppliers []SupplierRow // ID and Name only
	// Other is the supplier for products with none chosen, NeedsOther
	// whether there are any.
	Other      int64
	NeedsOther bool
	Totals     []PurchasePlanTotal
	Total      string // of them all; "" with one supplier or none
	NoCost     int    // ticked products with no cost on file, not in the totals
	Unjudged   int    // too new, or sold too little, to say
	NotCounted int
	Period     string
}

// PurchasePlanLine is one product to order.
type PurchasePlanLine struct {
	ProductID  int
	Name, Why  string
	Units      string // as typed
	SupplierID int64
	Offers     []string // each supplier's last price
	Order      string   // "3 cases of 12 (36 units) for $24.00"
	Seen       int64    // already on order when the page was shown
	Picked     bool
	Problem    string
}

// PurchasePlanTotal is what goes to one supplier.
type PurchasePlanTotal struct{ Supplier, Products, Cost string }
