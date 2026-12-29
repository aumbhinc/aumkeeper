package render

// RegisterReportView is the page that reads another register's sales report
// (/register-report, #1677): the upload, the choice of columns, or what the
// report means. Amounts are written out already, in the business's currency.
type RegisterReportView struct {
	Unavailable bool
	// Problem explains why the file could not be used.
	Problem string
	// MaxSize is the largest file taken, such as "3 MB".
	MaxSize string
	// Choose asks for columns that weren't recognised; nil when not needed.
	Choose *RegisterColumns
	// Dates and Sheet are the owner's answers, kept when the page comes back.
	Dates, Sheet string
	// Result is what the report means; nil before one is read.
	Result *RegisterResult
	// CanKeep: reports can be kept. Keep is the form for this one.
	CanKeep bool
	Keep    *RegisterKeep
}

// RegisterKeep is the form that keeps the report on the page. The file is
// chosen again, and Seen tells whether it is the same one.
type RegisterKeep struct {
	Problem   string
	Link      string // where to go about the problem
	LinkText  string
	Already   *RegisterRow // the same sales are kept already
	Replaced  bool         // and another report counts instead
	Seen      string
	Cautions  bool             // some of the page's warnings are kept with the report
	Hidden    []RegisterHidden // how the file was read
	Register  string
	Registers []string // the names used before
	// Period names the report's days; empty when the owner must give First
	// and Last, which can't be later than Today.
	Period, First, Last, Today string
	// Overlaps are kept reports for the same days, and Known their ids.
	Overlaps []RegisterRow
	Known    string
	// SameTotals are the newest kept reports with the same totals, whose
	// days the file can't tell from its own. OtherPeriod: the owner has said
	// that this one is for other days, up to the report SameTotalsID.
	SameTotals     []RegisterRow
	SameTotalsMore bool
	SameTotalsID   int64
	OtherPeriod    bool
	// Unfinished says that the last day isn't over.
	Unfinished string
}

type RegisterHidden struct{ Name, Value string }

// RegisterKeptView is the pages about kept reports: the list, one report, or
// the summary of 7 or 30 days.
type RegisterKeptView struct {
	Title, Subtitle string
	Message         string // what was just done
	Unavailable     bool
	Active          string // "7", "30", "kept" or ""
	List            *RegisterKeptList
	Report          *RegisterKeptReport
	Summary         *RegisterSummary
}

type RegisterKeptList struct {
	Rows []RegisterRow
	Next string // the page with older ones
}

type RegisterKeptReport struct {
	ID     int64
	Result *RegisterResult
	// Counts says for which days it counts; Facts who kept it and from what.
	Counts string
	Facts  []string
}

type RegisterSummary struct {
	Empty  string // why there is nothing to show
	Result *RegisterResult
}

// RegisterColumns is the form to say what each column holds.
type RegisterColumns struct {
	Message string // what wasn't found, for the owner
	Fields  []RegisterColumnField
}

// RegisterColumnField is one dropdown.
type RegisterColumnField struct {
	Name, Label string
	Missing     bool // the one the report can't be read without
	Options     []RegisterColumnOption
}

// RegisterColumnOption is one column of the file.
type RegisterColumnOption struct {
	Value, Label string
	Selected     bool
}

// RegisterResult is a read report.
type RegisterResult struct {
	Period string
	Read   string // how many rows, and what one row is
	Empty  bool   // no sales in the file

	Figures     []RegisterFigure
	Warnings    []string
	Suggestions []RegisterSuggestion
	Sections    []RegisterSection
	// Read notes: how the file was understood.
	Columns     []string
	Ignored     []string
	Notes       []string
	Skipped     []string
	SkippedMore int
}

// RegisterFigure is one stat card. Tone is "", "red" or "green".
type RegisterFigure struct {
	Key, Label, Value, Sub, Tone string
}

// RegisterSuggestion is one thing the owner may want to do.
type RegisterSuggestion struct {
	Title, Why, Money, Link, LinkText string
}

// RegisterSection is one list on the page.
type RegisterSection struct {
	ID, Title, Intro string
	Rows             []RegisterRow
	Rest             []RegisterRow // folded away
	Hidden           int           // more than the page shows
}

// RegisterRow is one line of a list.
type RegisterRow struct {
	Name, URL, Sub, Amount, Tag, Tone string
}
