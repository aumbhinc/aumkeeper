package render

// StockCountView is the shelf count pages (#432): the list and new count
// form when Count is nil, otherwise one count's review.
type StockCountView struct {
	Notice, Error string
	Token         string // one-time key for the new count form
	Since         string // newest stock movement when the form was opened
	Products      []CountProductRow
	// Paged: the catalog is too large for one page, so Products are those
	// from First to Last of Found that match Query.
	Paged                    bool
	Query                    string
	From, First, Last, Found int
	Previous, Next           string // addresses, "" for none
	Recent                   []CountSummaryRow
	Count                    *CountReview
}

// CountProductRow is a product on the new count form.
type CountProductRow struct {
	ID        int
	Name, SKU string
	Unit      string
	Stock     int
	Entered   string // typed count, kept after an error
}

// CountSummaryRow is a count in the recent list.
type CountSummaryRow struct {
	ID         int
	Status     string // "Draft", "Posted", "Discarded"
	When, By   string
	Products   int
	Difference string // "+2", "−3", "0"
}

// CountReview is one count with its lines.
type CountReview struct {
	ID          int
	Status      string
	Draft       bool
	Note        string
	CreatedBy   string
	CreatedAt   string
	PostedBy    string
	PostedAt    string
	Lines       []CountLineRow
	NeedsChoice int // lines that changed after counting
	Stale       int // lines counted again elsewhere since
}

// CountLineRow is one product's count on the review.
type CountLineRow struct {
	ProductID          int
	Name, SKU, Unit    string
	Expected, Counted  int
	Difference         string
	Negative, Positive bool
	Current            int
	Changed            bool
	ChangeNote         string // e.g. "Stock changed by −2 since you counted (1 movement)."
	Stale              bool
	KeepResult         int // stock after posting with CountKeepChanges
	Applied            string
}
