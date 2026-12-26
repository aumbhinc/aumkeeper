package render

// PurchasePlanView is what to order now, how many and from whom
// (/purchasing/plan).
type PurchasePlanView struct {
	Error     string
	Token     string // one-time key
	Lines     []PurchasePlanLine
	More      int           // products to order that aren't in Lines
	Cut       bool          // not every product was looked at
	Dropped   int           // ticked products that don't need ordering any more
	Suppliers []SupplierRow // ID and Name only
	// Other is the supplier for products with none chosen, NeedsOther
	// whether there are any.
	Other      int64
	NeedsOther bool
	Totals     []PurchasePlanTotal
	Total      string // of them all; "" with one supplier or none
	NoSupplier int    // ticked products with no supplier yet, not in the totals
	NoCost     int    // ticked products with no cost on file, not in the totals
	Covered    int    // running low, but in orders not sent yet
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
	Seen       int64    // in stock and in orders when the page was shown
	Shown      int64    // the supplier Order and Note are for
	Gone       bool     // the supplier chosen can't be ordered from any more
	Picked     bool
	Problem    string
	BadUnits   bool   // Problem is in the quantity
	Note       string // the quantity the chosen supplier's delivery time calls for
}

// PurchasePlanTotal is what goes to one supplier.
type PurchasePlanTotal struct{ Supplier, Products, Cost string }
