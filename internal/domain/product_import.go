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
)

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
	Removed                         int // products taken out again by an undo
	Attempts                        int
	LeaseToken                      string

	CreatedAt  time.Time
	FinishedAt *time.Time
}

// Processed counts the rows dealt with so far.
func (i ProductImport) Processed() int { return i.Created + i.Skipped + i.Failed }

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
