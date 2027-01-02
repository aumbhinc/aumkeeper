package render

import "aumkeeper/internal/domain"

// StockCountView is the shelf count pages (#432): the list and new count
// form when Count is nil, otherwise one count's review.
type StockCountView struct {
	Notice, Error string
	Token         string // one-time key for the new count form
	Since         string // newest stock movement when the form was opened
	Products      []CountProductRow
	Recent        []CountSummaryRow
	Count         *CountReview
	Business      int      // keys the numbers kept on the device
	Closed        []string // form tokens of posted or discarded counts
	File          *CountFileForm
	// Paged is set when the catalog is too large to send whole: Products
	// are then one page of it (#1395).
	Paged *CountPage

	Area string         // the area typed, kept after an error (#458)
	Into int            // the open count to add it to, likewise
	Open []OpenCountRow // drafts that another area can be added to

	Blind bool // for staff: what is expected is not shown
}

// OpenCountRow is a draft count that another area can be added to.
type OpenCountRow struct {
	ID              int
	Areas, When, By string
}

// CountFileForm is the page that reads a count from a file (#1747).
type CountFileForm struct {
	Adjust, AddRepeats bool
	Pasted, Note, When string
	Now                string // "now", "earlier" or not answered yet
	Zone               string // the business's time zone, beside When
	Token              string
}

// CountPage is the part of a large catalog that the count form shows.
type CountPage struct {
	Total int    // active products in all
	Found int    // those that match Query
	Shown int    // the first ones, on the page as it opens
	Query string // what was searched for, "" for the first page
	Next  int    // offset of the next rows, 0 when there are none
}

// CountProductRow is a product on the new count form.
type CountProductRow struct {
	ID        int
	Name, SKU string
	Unit      string
	Stock     int
	Entered   string // typed count, kept after an error
	Held      int    // units on open orders, already out of Stock
	Seen      string // the newest movement that Stock has in it, sent with the number
	Packs     []domain.CountPack
	Draft     bool // not for sale yet
	Unsure    bool // marked to count again, kept after an error
	Blind     bool // don't show Stock
}

// CountSummaryRow is a count in the recent list.
type CountSummaryRow struct {
	ID         int
	Status     string // "Draft", "Posted", "Discarded"
	When, By   string
	Products   int
	Difference string // "+2", "−3", "0"
	What       string // "", "Changes" or "Undo"
	JoinedInto int    // the count its areas were added to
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
	NearChoice  int // of those, the ones that changed about when they were counted
	Stale       int // lines counted again elsewhere since

	Adjust, Undo bool // adds or takes away, or puts back; otherwise a count
	Source       string
	AsOf         string // the moment a file's count is compared with
	Seen         string // which movements of each changed product the page shows
	Total        int    // all lines; Lines holds the first, those that differ before the rest
	More         int    // lines not shown
	Differ       int
	Up, Down     int    // units found and missing
	Value        string // of the difference at recorded cost, or ""
	NoCost       int    // products that differ and have no cost
	Left         domain.CountLeftOut
	LeftRows     []domain.CountProblem // the first of Left.Rows
	Undoes       int
	UndoneBy     int
	CanUndo      bool
	UndoPlan     *CountUndoPlan

	Areas       []CountAreaRow
	PartAreas   int            // products that some areas have no number for
	Drafts      int            // products that are not for sale yet
	JoinedInto  int            // the count this one was added to
	JoinTo      []OpenCountRow // older open counts it can be added to
	JoinFrom    []OpenCountRow // newer ones that can be added to this
	ReplaceInto int            // the count that already has these numbers, after an error
	Area        string         // the area name typed when adding it

	Unsure     int          // products to count again before posting
	Recheck    []RecheckRow // their numbers
	Blind      bool         // for the person who counted: nothing expected is shown
	CanDiscard bool         // with Blind, when nobody else counted here
}

// RecheckRow is one number to count again.
type RecheckRow struct {
	ProductID int
	Name, SKU string
	AreaID    int64
	Area      string
	Counted   int
}

// CountAreaRow is one area of a count, such as the stock room.
type CountAreaRow struct {
	ID              int64
	Name, By, When  string
	Products, Units int
}

// CountUndoPlan is what undoing would do, before it is done.
type CountUndoPlan struct {
	Back  int               // products put back
	Zeros int               // found at 0 without a change: that is taken back too
	Left  []domain.UndoLine // the first that stay as they are
	More  int               // others that stay
	Seen  string            // identifies this plan, sent back to confirm it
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
	KeepResult         int  // stock after posting with CountKeepChanges
	Near               bool // changed about when it was counted
	AfterResult        int  // then, stock after posting with CountAfterNear
	Applied            string
	Held               int // units on open orders, draft counts only
	Areas              []domain.CountLineArea
	Missing            string // the areas without a number for it
	Between            bool   // stock moved after one area was counted and before another
	Draft              bool   // not for sale yet
	Unsure             bool   // to be counted again
}
