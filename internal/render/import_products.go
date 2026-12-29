package render

// ImportProductsView is the product import page: the upload, the preview of
// what it would do, or the result of a commit.
type ImportProductsView struct {
	// Files: any Excel or CSV list is accepted and added in the background.
	Files bool
	// Menus: a menu's web page, PDF or photo can be read (#1103).
	Menus       bool
	MenuAddress string // what was typed, after a refusal
	// Recent are the business's past imports.
	Recent []ImportFileRow
	// Stage is "form", "preview" or "done".
	Stage string
	// Menu offers the sample menu, for restaurants (#1298).
	Menu bool
	// Problem explains why the file could not be used.
	Problem string
	// Source names a recognised export file, such as "Shopify product
	// export file"; empty for a spreadsheet in AumKeeper's own columns.
	Source  string
	Ignored []string // columns in the file that are not used
	Notes   []string // how the file was read
	Rows    []ImportProductsRow
	Create  int
	Skip    int
	Errors  int
	// CSV carries the previewed file into the commit form, so the commit
	// adds exactly what was previewed.
	CSV string
	// RequestKey is the commit form's one-time key.
	RequestKey string

	Created, Skipped, Failed int
}

// ImportProductsRow is one spreadsheet row in the preview.
type ImportProductsRow struct {
	Line   int
	Name   string
	SKU    string
	Label  string // what happens: "Will add", "Skipped", "Fix this row"
	Reason string

	Barcode     string
	Price, Cost float64
	Stock       int
	// MadeToOrder: a dish that sells at once and keeps no stock (#1432).
	MadeToOrder bool
}

// ImportFileRow is a past import in the list.
type ImportFileRow struct {
	ID                             int64
	Name, When, By, Status, Result string
}

// ImportFileView is one uploaded product file: the check before anything is
// added, the progress, or the result.
type ImportFileView struct {
	ID       int64
	Name     string
	Status   string // a domain import status
	Revision int
	Problem  string

	// The check.
	Source               string // a recognised export file
	NeedsName            bool
	Sheet                string   // the worksheet that is read; empty for a CSV file
	OtherSheets          []string // those that aren't
	NoHeader             bool
	Fields, MoreFields   []ImportFieldChoice
	MoreOpen             bool
	Ignored, Notes       []string
	IgnoredCount         int
	Create, Skip, Errors int
	Units                int
	Value                float64
	// The owner's answer to "Is this a food menu, made to order?": "yes",
	// "no" or "" for none yet (#1432). MenuColumn: a column says it per row.
	Menu                   string
	MenuColumn             bool
	Dishes                 int // products to add that are made to order
	Adding, NotAdding      []ImportProductsRow
	MoreAdding, MoreNotAdd int
	// Doubts are rows that look unlike the rest of the file, or unlike
	// their product in the catalog, with the reason in Reason and what was
	// read in Price and Stock. They are not refused (#1420).
	Doubts     []ImportProductsRow
	MoreDoubts int

	// Products already in the catalog (#1414).
	Matched     int
	Updatable   []ImportUpdateChoice
	Update      int
	Changes     []ImportChangeRow // the largest first
	MoreChanges int
	BigChanges  int // figures that are ImportFigure.Big
	Unlike      int // updated products whose name in the file is quite different
	// Products you stock that become made to order, and dishes that become
	// stocked, as the owner ticked (#1432).
	ToDishes, ToStocked int
	// StockedNote says which stock those dishes start counting.
	StockedNote string
	// FreeDishes become dishes made to order that sell at 0 with no stock
	// limit, which the owner confirms with a tick; FreeNames names them
	// (#1432).
	FreeDishes int
	FreeNames  string
	// FreeList is every one of them, in file order, shown in full whatever
	// the cap on Changes (#1432).
	FreeList    []ImportNamed
	UpdateOnly  bool // rows that match no product are skipped, not added
	ShowsOnline bool // a name, description or category is to be updated
	Digest      string

	// A menu (#1103): how it was read, and every product on it.
	IsMenu     bool
	ReadNotes  []string
	MenuGroups []ImportMenuGroup
	Unpriced   int
	Priced     int
	Confirmed  bool // the owner has said the prices are right
	ForSale    int  // products of a finished menu that can be sold now
	Drafts     int  // and those that can't yet

	// Progress and result.
	Total, Processed, Percent         int
	Created, Skipped, Failed, Removed int
	Kept                              int // left in place by an undo
	Updated, Restored                 int
}

// ImportFieldChoice is one product detail and the columns it can be read
// from.
type ImportFieldChoice struct {
	Key, Label string
	Chosen     int // column number, or -1
	Columns    []ImportColumnChoice
	Sample     string // values in the chosen column
}

type ImportColumnChoice struct {
	Index int
	Name  string
}

// ImportMenuGroup is a menu's products under one of its headings.
type ImportMenuGroup struct {
	Category string
	Rows     []ImportMenuRow
}

// ImportMenuRow is one product of a menu, which the owner can correct.
type ImportMenuRow struct {
	Index                             int
	Name, Variant, Price, Description string
	Read                              bool // the price is read, not typed
	Skip                              bool // already in the catalog
	Reason                            string
}

// ImportUpdateChoice is a detail the import may change on existing products.
type ImportUpdateChoice struct {
	Key, Label string
	Checked    bool
	Count      int // products on which it changes
}

// ImportChangeRow is a product already in the catalog and what changes.
type ImportChangeRow struct {
	Name, SKU string // as in the catalog
	Theirs    string // the file's name for it, if that differs
	Unlike    bool   // the two names have no word in common
	Archived  bool
	// Free: it becomes a dish made to order that sells at 0, with no stock
	// limit (#1432).
	Free    bool
	Figures []ImportFigure
}

// ImportNamed is a product by name and SKU.
type ImportNamed struct {
	Name, SKU string
}

// ImportFigure is an old and a new value. Amount is false for stock. With
// Text it is Was and Now, such as a name.
type ImportFigure struct {
	Label    string
	Text     bool
	Was, Now string
	Old, New float64
	Amount   bool
	Big      bool // a price or cost by more than half; stock to 0 or at least threefold
}

// DoubtCount is how many rows look unlike the rest of the file.
func (v ImportFileView) DoubtCount() int { return len(v.Doubts) + v.MoreDoubts }
