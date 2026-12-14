package render

// StaffReviewView is the weekly staff review (#430): what to fix and whom
// to coach, from the week's schedule, punches, checklists and tasks.
type StaffReviewView struct {
	Unavailable bool
	Range       string // e.g. "Dec 7 – Dec 13, 2026"
	Week        string // YYYY-MM-DD of the Monday
	PrevWeek    string
	NextWeek    string
	ThisWeek    string
	Timezone    string

	SchedulePublished bool
	Drafts            int
	ChecklistsSetUp   bool
	// ChecklistsUnavailable and TasksUnavailable mark parts that could not
	// be read, so they are shown as unknown rather than as zero.
	ChecklistsUnavailable bool
	TasksUnavailable      bool

	Scheduled, Worked, Approved string // decimal hours, e.g. "38.50"
	TasksDue, TasksDone         int
	// Cost is the scheduled cost of hourly staff; empty unless the viewer
	// may see pay.
	Cost string

	Exceptions []ReviewExceptionView
	Rows       []StaffReviewRowView
	Days       []ChecklistDayView
}

// ReviewExceptionView is one thing to fix, linked to its record.
type ReviewExceptionView struct {
	Kind, Who, What, When, Link string
}

// StaffReviewRowView is one person's week.
type StaffReviewRowView struct {
	Name                        string
	Scheduled, Worked, Approved string
	HasSchedule, HasPunches     bool
	Unapproved                  int
	TasksDue, TasksDone         int
	TasksLate, DoneOther        int
	Exceptions                  int
	NoActivity                  bool
	Cost                        string
}

// ChecklistDayView is one day's checklists.
type ChecklistDayView struct {
	Label       string // e.g. "Mon 7"
	State       string // services.ChecklistDay* state
	Done, Total int
	Incomplete  []string
}
