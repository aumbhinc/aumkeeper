package render

// StaffBulkView is the page that adds many staff at once: the list, or the
// check of what adding it would do.
type StaffBulkView struct {
	Checking bool
	Problem  string
	// List is the text as sent, so the check adds exactly what it showed.
	List    string
	FormKey string
	Rows    []StaffBulkRow
	Add     int
	Skip    int
	Fix     int
	// Headings is set when the first line was read as column names; Ignored
	// lists the columns not used.
	Headings bool
	Ignored  []string
	// Done is set after adding, when some lines were not saved. Added is
	// how many were.
	Done  bool
	Added int
}

// StaffBulkRow is one line of the check.
type StaffBulkRow struct {
	Line    int
	Name    string
	Details string // role, phone and email
	Label   string // "Will add", "Skipped", "Fix this line"
	Reason  string
}
