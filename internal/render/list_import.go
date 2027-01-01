package render

// ListImportView is the page that adds many tasks, customers or orders at
// once: the list, or the check of what adding it would do.
type ListImportView struct {
	Kind        string // the page's path: "tasks", "schedule", "ledger" ...
	Nav         string // the navigation item to mark
	Title       string
	Intro       string
	Label       string
	Help        string
	Columns     string // the column names a spreadsheet may use
	Placeholder string
	One, Many   string     // "task", "tasks"
	Example     [][]string // the downloadable sample: column names and a row
	// Recent are the lists added lately, and Notice what an undo did.
	Recent []ListImportPast
	Notice string
	// AskWeek shows the week a schedule is for (Week, 2026-12-28).
	AskWeek   bool
	Week      string
	WeekLabel string

	Checking bool
	Problem  string
	List     string // see services.ListPlan.Text
	Day      string // see services.ListPlan.Day
	Removed  bool
	Rows     []ListImportRow
	Add      int
	Skip     int
	Fix      int
	Headings bool
	Ignored  []string
	Near     []ListImportNear // columns read under another name
	Unclear  []string         // columns that could each be one, so not read
	Unread   []string         // parts of the file that were not read
	// Money says how orders are priced and taxed.
	Money string
	// Warn is something the owner should know before adding.
	Warn string
	// Done is set after adding, when some rows were not saved.
	Done  bool
	Added int
	// Already is how many were there already when adding.
	Already int
}

// ListImportPast is one list that was added.
type ListImportPast struct {
	ID      int64
	When    string
	By      string
	Count   string // "12 tasks"
	Undone  string // what undoing did, once undone
	Warning string // what undoing would do
}

// ListImportRow is one row of the check.
type ListImportRow struct {
	Line    int
	Name    string
	Details string
	Label   string // "Will add", "Skipped", "Needs a fix"
	Reason  string
	Notes   []string
	Total   string // an order's total
}

// ListImportNear is a column whose name was not known exactly.
type ListImportNear struct {
	Heading, As string
	CanLeave    bool
}
