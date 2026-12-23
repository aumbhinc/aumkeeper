package render

// RoutinesView is the owner's setup page (/routines).
type RoutinesView struct {
	Unavailable, IsOwner    bool
	Notice, Error           string
	Shifts, Open, Close     string // settings, as typed
	Packages                []RoutinePackage
	Drafts, Running         []RoutineGroup
	DraftCount, ActiveCount int
	UpTo                    int // the last draft shown
	PerDay                  int
	Missing                 []string
	OpenRoles               []string
	Edit                    *RoutineForm
	Staff                   []Option
	Priorities, Columns     []string
}

// RoutinePackage is a ready-made set an owner can choose.
type RoutinePackage struct {
	Key, Name, About string
	Count            int
}

// RoutineGroup is a category and its routines.
type RoutineGroup struct {
	Name string
	Rows []RoutineRow
}

// RoutineRow is one routine as listed.
type RoutineRow struct {
	ID                                         int
	Title, HowOften, Next, Who, Location       string
	Priority, PriorityLabel, Status            string
	Steps, Proof                               []string
	Approval, StartsPaused, CanResume, CanStop bool
	Source, Confirm                            string
}

// RoutineForm is the edit form.
type RoutineForm struct {
	ID                                                        int
	Title, Role, StaffID, Location, Priority, HowOften, Steps string
	DueMinutes                                                string
	Approval                                                  bool
	Error                                                     string
}

// RoundCard is one round in a list.
type RoundCard struct {
	ID                                int
	Title, Due, Location, Who, Status string
	Critical, Late, Flagged, Repair   bool
	CheckNote, DoneBy                 string
	Readings                          []RoundReading
	Note                              string
	HasPhoto                          bool
}

// RoundReading is one recorded value.
type RoundReading struct {
	Label, Value string
	Out          bool
}

// RoundView is one round's page (/rounds/{id}).
type RoundView struct {
	Card         RoundCard
	Open, Missed bool // Open: a result can still be recorded
	Repairs      []Option
	Report       string
	Steps        []string
	Proof        []RoundProof
	Approval     bool
	Note, Broken string
	Error        string
}

// RoundProof is one thing to record.
type RoundProof struct {
	Index                     int
	Kind, Label, Limit, Value string
}

// RoutineReportView is a shift handover or an owner's summary.
type RoutineReportView struct {
	Unavailable                              bool
	Notice, Error                            string
	Range, Heading, Period                   string
	Ranges                                   []Option
	Total, Done, Late, Waiting, Missed, Open int
	Percent                                  int
	ToCheck, Attention, StillOpen            []RoundCard
	People                                   []RoundPersonRow
}

// RoundPersonRow is what one person finished, next to their hours.
type RoundPersonRow struct {
	Name           string
	Done, Late     int
	Hours, PerHour string
}
