package render

// RoutineFitNotice is the one notice a published week gets when its crew
// can't do the routines that are on (#1429). It never stops a publish.
type RoutineFitNotice struct {
	Failed bool     // it could not be checked
	Shifts int      // shifts with something that doesn't fit
	Lines  []string // the first few of them, in words
	More   bool     // work a rule or safety asks for doesn't fit
	URL    string   // the week's page, with what doesn't fit and better times
}

// CrewFitView is a published week's crew against the routines
// (/routines/fit).
type CrewFitView struct {
	Error, Notice                       string
	Week, WeekLabel, PrevWeek, NextWeek string // Mondays, 2006-01-02
	Checked                             bool
	Why                                 string // why nothing was checked
	Free                                int    // percent of a shift counted as free for routines
	Shifts                              []FitShiftView
	More, Alone, Cut                    bool
	Moves                               []FitMoveView
	// Batch is the last tap's, while it can be undone; Changed is what it
	// changed.
	Batch   int
	Changed []FitMoveView
}

// FitShiftView is one shift of one day that can't do its work.
type FitShiftView struct {
	Name      string
	People    int
	Conflicts []LoadConflict
}

// FitMoveView is a suggested time. Pick is what the form sends back.
type FitMoveView struct {
	Pick, Title, From, To string
}
