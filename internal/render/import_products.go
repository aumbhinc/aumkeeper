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
	Source                 string // a recognised export file
	NeedsName              bool
	Sheet                  string   // the worksheet that is read; empty for a CSV file
	OtherSheets            []string // those that aren't
	NoHeader               bool
	Fields, MoreFields     []ImportFieldChoice
	MoreOpen               bool
	Ignored, Notes         []string
	IgnoredCount           int
	Create, Skip, Errors   int
	Units                  int
	Value                  float64
	Adding, NotAdding      []ImportProductsRow
	MoreAdding, MoreNotAdd int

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
