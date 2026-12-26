package render

// BulkPriceView is the page that changes many prices at once
// (/products/prices): choosing them, or one change with its result.
type BulkPriceView struct {
	Problem, Note string

	// Choosing.
	Kinds                   []BulkEditTab // shelf, online, wholesale
	Kind, KindLabel         string
	Action, Way             string // "percent"; "up" or "down"
	Percent, Amount, Margin string // as typed
	Ends                    []BulkEditOption
	End                     string
	Search, Category, Under string
	Categories              []string
	Narrowed, All           bool
	Rows                    []BulkPriceRow
	Total, First, Last      int
	Page                    int // to come back to after a refused form
	PrevURL, NextURL        string
	CountText               string
	Recent                  []BulkEditPast
	Symbol                  string // of the business's currency

	// One change. Stage is "prepared", "applied" or "undone".
	Stage             string
	ID                int64
	Heading, Summary  string
	Facts             []string
	Lines             []BulkPriceLine
	ApplyLabel        string
	CanApply, CanUndo bool
	BelowCost         int    // new prices that lose money
	Agreed            string // names those prices, to send back
	OnlineURL         string
}

// BulkPriceRow is a product that can be chosen.
type BulkPriceRow struct {
	ID                        int64
	Name, Price, Cost, Margin string // Cost and Margin "" when unknown
	BelowCost, Checked        bool
}

// BulkPriceLine is a product's price before and after, or why it is left out.
type BulkPriceLine struct{ Name, Before, After, Margin, Warning, State string }
