package render

// SupportView is the support cases pages (#460): the list, the form to open
// a case and one case with its history.
type SupportView struct {
	// Mode is "list", "new" or "detail".
	Mode          string
	Notice, Error string
	Unavailable   bool
	// CanManage lets the viewer assign, set a due date, mark waiting,
	// resolve and reopen (owners and admins).
	CanManage bool

	// List.
	Filter       string // open, mine, resolved, all
	CustomerID   int    // when the list is one customer's cases
	CustomerName string
	Rows         []SupportRow
	OpenCount    int

	// New case form.
	FormCustomerID, FormOrderID int
	FormOrderCode               string
	Kinds                       []SupportOption
	FormKind, FormSubject       string
	FormDetails, FormDue        string

	// One case.
	Case   SupportRow
	Events []SupportEventRow
	People []SupportPersonRow
	// DueValue is the due date for the date field (2006-01-02).
	DueValue string
}

// SupportOption is a choice in a select.
type SupportOption struct{ Value, Label string }

// SupportPersonRow is someone a case can be assigned to.
type SupportPersonRow struct {
	UserID   int
	Name     string
	Selected bool
}

// SupportRow is one case, ready to show.
type SupportRow struct {
	ID                      int
	CustomerID              int
	Customer                string
	OrderID                 int
	OrderCode               string
	Kind, KindLabel         string
	Subject, Details        string
	Status, StatusLabel     string
	Assignee                string
	Due                     string
	Overdue                 bool
	Resolution              string
	ResolvedOn, ResolvedBy  string
	Reopened                int
	OpenedOn, OpenedBy      string
	Resolved, Waiting, Open bool
}

// SupportEventRow is one entry in a case's history.
type SupportEventRow struct {
	Kind, Label, Body, Who, When string
	IsNote                       bool
}
