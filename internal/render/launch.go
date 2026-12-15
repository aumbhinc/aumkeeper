package render

// LaunchView is the seven-day launch page (#387).
type LaunchView struct {
	Notice, Error string
	Unavailable   bool
	Started       bool
	// CanManage lets the viewer start the guide and record the weekly
	// review (owners and admins).
	CanManage bool
	Today     string // e.g. "Tue, Dec 15"
	Timezone  string

	Done, Total int
	Next        int
	NextTitle   string
	Late        int
	Missing     int
	Days        []LaunchDayRow

	// ReviewReady shows the weekly review form after day seven.
	ReviewReady bool
	Reviewed    bool
	// Outcome is what the member recorded (or, before the review, the day
	// seven notes to start from).
	Outcome       string
	Decision      string
	DecisionLabel string
	DecisionNote  string
	ReviewedOn    string
	FollowUp      bool
}

// LaunchDayRow is one day of the guide.
type LaunchDayRow struct {
	Day                          int
	Title, Task, Prompt          string
	Link, LinkLabel              string
	Due                          string
	State                        string // done, next, blocked or missing
	Late, IsToday                bool
	BlockedBy                    int
	BlockedByTitle               string
	Notes                        string
	CanFinish, CanReopen, Locked bool
	// Manage is true when the viewer may change the day (owners, admins).
	Manage bool
}
