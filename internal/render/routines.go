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
	RequiredCount           int
	HasSite                 bool
	Places, Features        []RoutineChoice
	Nights                  []RoutineChoice
	Seen                    string // fingerprint of the drafts shown
	Ask, Gaps, Alone        []string
	Cook, CookConfirmed     bool // ask whether a cook stays, and the answer
	NoEmails                bool // no manager gets emails about emergencies
	PerDay                  int
	Missing                 []string
	OpenRoles               []string
	Edit                    *RoutineForm
	Staff                   []Option
	Priorities, Columns     []string
	Todo                    []RoutineStep // from setting up to the first results
	TodoLeft                int
	Next                    *RoutineStep // what to do now
	Cover                   NightCheck
	OwnCount                int // routines of their own, to take along
	// Estimate is set while answers that AumKeeper staff entered under
	// support access wait for the owner to confirm them (#1683).
	Estimate *RoutineEstimate
}

// RoutineStep is one step of getting started. Done comes from what is
// saved, never from a tick. Look steps can't be known, so they are not
// counted.
type RoutineStep struct {
	Name, Hint, URL string
	Done, Look      bool
}

// ResultsView compares four weeks before the routines with now
// (/routines/results).
type ResultsView struct {
	Unavailable            bool
	Started, Before, After string
	Ready                  string // when the second side can first be shown
	AfterDays              int
	NewSales               bool // sales were first rung up around the baseline
	RanBefore              bool // routines already ran in the baseline
	Old                    bool // the baseline is over a year back
	Rows                   []ResultRow
	Records                []ResultRecord
}

// WeekView is the owner's weekly report (/routines/week).
type WeekView struct {
	Unavailable, Started, Compare bool
	RanBefore                     bool // routines already ran in the baseline
	NewSales                      bool // sales were first rung up around the baseline
	Period, Before                string
	Better, Worse, Other          []ResultRow
	Costs                         []ResultRow
	Repairs                       []WeekProblem
	RepairCount                   int
	Missed, Overdue, Reports      []WeekProblem
	OutOfRange                    []WeekProblem
}

// WeekProblem is one thing to solve.
type WeekProblem struct {
	Title, Detail string
	Critical      bool
}

// ResultRow is one measure. A side with no figure says why.
type ResultRow struct {
	Name, About, Before, After, WhyBefore, WhyAfter, Change string
	// Note qualifies the figures, as "incomplete" does when part of a
	// gross profit rests on the owner's estimates for dishes (#1158).
	Note          string
	Better, Worse bool
}

// ResultRecord is how complete the baseline is for one kind of record.
type ResultRecord struct {
	Name, Have, Need string
	OK               bool
}

// RoutineEstimate is the answers an owner is asked to confirm.
type RoutineEstimate struct {
	When       string   // the day staff entered them, business time
	Lines      []string // every answer, in words
	Seen       string   // fingerprint of what is shown
	CanConfirm bool     // the owner can; an admin is told to ask them
}

// RoutineChoice is one thing to tick or pick.
type RoutineChoice struct {
	Value, Label string
	On           bool
}

// WorkloadView says whether a crew can do the work (/routines/workload).
type WorkloadView struct {
	Error        string
	Free         int  // percent of a shift
	FromSchedule bool // the crew came from the published schedule
	Nights       NightCheck
	Crews        []CrewRow
	Loads        []LoadRow
	Moves        []LoadMove
	Cut          bool // time ran out before every time was tried
}

// NightCheck is what the published schedule says about the nights ahead. All
// empty: nobody works at night.
type NightCheck struct {
	Failed  bool // it could not be read
	Unknown bool // the owner hasn't said who works at night
	None    bool // nothing published
	Nights  int  // how many it checked
	Last    string
	Hours   string
	Someone string   // a night with somebody, though the owner said nobody works
	Gaps    []string // too few people, one line a night
}

// CrewRow is one shift's crew, as typed.
type CrewRow struct {
	Name string
	Jobs []CrewJob
}

// CrewJob is how many hold a job on a shift.
type CrewJob struct {
	Field, Job string
	Count      int
}

// LoadRow is one shift's estimate on its busiest day.
type LoadRow struct {
	Name                           string
	People, Rounds, Required, Load int
	Hours                          string
	NoCrew                         bool
	Passed                         int
	Conflicts                      []LoadConflict
}

// LoadConflict is one round that does not fit.
type LoadConflict struct {
	At, Title, Why string
	Required       bool
}

// LoadMove is a suggested time.
type LoadMove struct {
	ID              int
	Title, From, To string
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
	Source, Confirm, Basis, Qualified          string
	Required                                   bool
}

// RoutineForm is the edit form.
type RoutineForm struct {
	ID                                                        int
	Title, Role, StaffID, Location, Priority, HowOften, Steps string
	DueMinutes                                                string
	Approval, Required                                        bool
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
	Basis        string
	Qualified    string
	Report       string
	Joined       string // the time of the report this one was added to
	NewToken     string // for the form that reports something else
	Emergency    bool   // somebody may be in danger: say to call 911 first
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
	Why                       string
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

// RoutineImportView is what a spreadsheet would add, before anything is
// saved (/routines/import).
type RoutineImportView struct {
	Data           string // the file, sent back with the owner's choice
	Sheet          string // the worksheet read; "" for CSV
	Choose         []RoutineImportSheet
	Hidden, Others []string // worksheets not read
	HiddenRows     string   // rows hidden in Excel, read all the same
	Rows           []RoutineImportRow
	New, Have      int
}

// RoutineImportSheet is a worksheet to choose.
type RoutineImportSheet struct {
	Name           string
	Hidden, Unread bool
	Rows           int // under the headings
}

// RoutineImportRow is one row as it would be saved.
type RoutineImportRow struct {
	Line                                  int
	Title, HowOften, Who, Where, Priority string
	Due                                   string
	Steps, Proof                          []string
	Approval, Have                        bool
}
