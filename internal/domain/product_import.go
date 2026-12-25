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
// catalog: old and new value of each figure it changes, nil for the others.
// Prices and costs are in cents.
type ImportChange struct {
	ProductID int       `json:"product"`
	Price     *[2]int64 `json:"price,omitempty"`
	Cost      *[2]int64 `json:"cost,omitempty"`
	Stock     *[2]int64 `json:"stock,omitempty"`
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
