package render

// BulkEditView is the page that changes many records at once
// (/bulk-edit/{kind}): choosing them, or one change with its result.
type BulkEditView struct {
	Path, Back    string
	Kind          string // in the address
	Title         string // "Staff"
	One, Many     string
	Problem, Note string

	// Choosing.
	Fields              []BulkEditTab
	Field, FieldLabel   string
	Options             []BulkEditOption // for a field with fixed values
	Number, Text        bool
	People, Date        bool
	Days, Way           string // how far a date moves, after a problem
	Max                 int
	Action, Find, Value string // what was typed, after a problem
	Search, Status      string
	HasStatus           bool
	Records             []BulkEditRecord
	Total, First, Last  int
	All                 bool // "everything that matches" is chosen
	PrevURL, NextURL    string
	Recent              []BulkEditPast
	CountText           string

	// One change. Stage is "prepared", "applied" or "undone".
	Stage            string
	ID               int64
	Heading, Summary string
	Facts            []string
	Lines            []BulkEditLine
	More             int // records not listed
	ApplyLabel       string
	CanApply         bool
	CanUndo          bool
}

type BulkEditTab struct {
	Key, Label, URL string
	Current         bool
}

type BulkEditOption struct{ Value, Label string }

type BulkEditRecord struct {
	ID          int64
	Name, Value string
	Checked     bool
}

type BulkEditLine struct{ Name, Before, After, State string }

type BulkEditPast struct{ URL, Text, When string }
