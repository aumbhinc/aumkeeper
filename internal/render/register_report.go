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
