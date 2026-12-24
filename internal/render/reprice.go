package render

// RepriceView is the page where an owner enters every price again in
// another currency (/data/currency, #1530).
type RepriceView struct {
	Error    string
	Business string
	// Country is the country the business moves to.
	Country, CountryName string
	OldMoney, NewMoney   string // "US dollar ($)", "Nepalese rupee (Rs)"
	Example              string // "Rs 1,250.00"
	Version              string
	// Review: the new prices are shown for approval instead of boxes.
	Review bool
	Rows   []RepriceRow
	// NotListed counts products left off a very long list; they become
	// drafts to price later.
	NotListed int
	// Drafts names the products that will become drafts, on review.
	Drafts        []string
	DraftUnpriced bool
	// SameNumber counts new amounts with the old amount's number, which
	// may be a dollar price typed again by habit.
	SameNumber int
}

// RepriceRow is one amount to enter again.
type RepriceRow struct {
	Key      string // form field name
	Product  string // set on a product's first row only
	Label    string // "Price", "Cost"
	Old      string // "$25.00"
	Value    string // as typed
	New      string // "Rs 1,250.00", on review; "" when left blank
	Required bool
	Same     bool
	Error    string
}
