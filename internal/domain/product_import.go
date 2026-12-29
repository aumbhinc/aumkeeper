package domain

import "time"

// Product import statuses (#627).
const (
	ImportDraft   = "draft"   // uploaded; the owner is checking the preview
	ImportQueued  = "queued"  // approved, waiting for the worker
	ImportRunning = "running" // products are being added
	ImportDone    = "done"
	ImportFailed  = "failed" // stopped after repeated errors; can be continued
	ImportUndoing = "undoing"
	ImportUndone  = "undone"

	// A menu (#1103) is read before there is a draft to check.
	ImportReading = "reading"
	ImportUnread  = "unread" // it couldn't be read; Note says why
)

// Kinds of import.
const (
	ImportKindFile = "file" // a spreadsheet
	ImportKindMenu = "menu" // a menu read from a web page, PDF or photo
)

// Outcomes of an imported row.
const (
	ImportRowCreated = "created"
	ImportRowSkipped = "skipped"
	ImportRowFailed  = "failed"
	// An existing product was changed (#1414), and after an undo it was
	// changed back, or kept because someone has changed it since.
	ImportRowUpdated  = "updated"
	ImportRowRestored = "restored"
	ImportRowKept     = "kept"
)

// ImportChange is what an import does to a product that is already in the
// catalog: old and new value of each detail it changes, nil for the others.
// Prices and costs are in cents.
type ImportChange struct {
	ProductID   int        `json:"product"`
	Price       *[2]int64  `json:"price,omitempty"`
	Cost        *[2]int64  `json:"cost,omitempty"`
	Stock       *[2]int64  `json:"stock,omitempty"`
	Name        *[2]string `json:"name,omitempty"`
	Brand       *[2]string `json:"brand,omitempty"`
	Description *[2]string `json:"description,omitempty"`
	Category    *[2]string `json:"category,omitempty"`
	// MadeToOrder turns a stocked product into a dish made when it is
	// ordered, or back (#1432). Only the owner's tick changes it.
	MadeToOrder *[2]bool `json:"madeToOrder,omitempty"`
	// Counted is the stock still on record when a dish becomes a stocked
	// product with no count of its own from the file: those units are
	// counted again as they are, so the owner is shown them and the row is
	// left alone if they change before it runs. With a count from the file,
	// Stock says both figures instead.
	Counted *int64 `json:"counted,omitempty"`
	// Priced is the price on record, in cents, of a product that the change
	// makes a dish without changing its price (#1432). The dish sells at it
	// with no stock limit, so the owner is shown it, and the row is left
	// alone if the price changes before it runs.
	Priced *int64 `json:"priced,omitempty"`
}

// FreeDish reports that the change makes a product a dish made to order
// that will sell at 0, with no stock limit (#1432): the owner has to
// confirm it, since that is far more often a missing price than a free dish.
func (c ImportChange) FreeDish() bool {
	if c.MadeToOrder == nil || !c.MadeToOrder[1] {
		return false
	}
	if c.Price != nil {
		return c.Price[1] <= 0
	}
	return c.Priced == nil || *c.Priced <= 0
}

// ImportText is an old and a new text. Key is its column in products.
type ImportText struct {
	Key, Label string
	Value      [2]string
}

// Texts are the texts that c changes.
func (c ImportChange) Texts() (out []ImportText) {
	for _, f := range []struct {
		key, label string
		v          *[2]string
	}{{"name", "Name", c.Name}, {"brand", "Brand", c.Brand}, {"description", "Description", c.Description}, {"category", "Category", c.Category}} {
		if f.v != nil {
			out = append(out, ImportText{f.key, f.label, *f.v})
		}
	}
	return out
}

// Empty reports that nothing changes.
func (c ImportChange) Empty() bool {
	return c.Price == nil && c.Cost == nil && c.Stock == nil && c.MadeToOrder == nil && len(c.Texts()) == 0
}

// ProductImport is one uploaded product file and what became of it.
type ProductImport struct {
	ID          int64
	WorkspaceID int
	User        User // who uploaded it: ID and email
	FileName    string
	Status      string
	File        []byte // stored rows; only loaded when asked for
	Mapping     []byte // JSON
	Revision    int
	Kind        string
	Note        string // how a menu was read, or why it wasn't
	// WordingAllowed: the person who uploaded a menu said the business may
	// use its descriptions. Without it none are kept.
	WordingAllowed bool

	Total, Created, Skipped, Failed int
	Removed                         int    // products taken out again by an undo
	Updated                         int    // existing products changed
	Restored                        int    // changed back by an undo
	Basis                           []byte // approved changes; only loaded for the worker
	Attempts                        int
	LeaseToken                      string

	CreatedAt  time.Time
	FinishedAt *time.Time
}

// Processed counts the rows dealt with so far.
func (i ProductImport) Processed() int { return i.Created + i.Updated + i.Skipped + i.Failed }

// Active reports whether the worker has something to do.
func (i ProductImport) Active() bool {
	return i.Status == ImportQueued || i.Status == ImportRunning || i.Status == ImportUndoing
}

// ProductImportRow is what happened to one row of a file.
type ProductImportRow struct {
	Position  int
	Line      int
	Name, SKU string
	Outcome   string
	Reason    string
	ProductID int
}
