package render

// ProductBulkView is a page for changing many products at once (#1699).
type ProductBulkView struct {
	// Step is "choose" (which category), "check" (what would change, before
	// anything does) or "suggest".
	Step, Action string
	Back         string // the list, with its filters
	Error        string
	Changed      bool // the products differ from those checked before

	// The products chosen, sent on to the next step.
	All                            bool
	IDs, Q, Show, Category, Family string
	Groups                         []string

	Total  int
	Names  []string
	More   int // chosen but not named
	Change int
	Same   int // already as asked
	Moves  []ProductBulkMove
	To     string // the category asked for
	Seen   string

	Categories []string
	// Suggest
	Suggestions    []ProductSuggestion
	Filed, Unfiled int
}

// ProductBulkMove is how many products go from one category to another.
type ProductBulkMove struct {
	From, To string
	N        int
}

// ProductSuggestion is one group of products that look like a category.
type ProductSuggestion struct {
	Key, Category, Reason string
	Count                 int
	Examples              []string
}
