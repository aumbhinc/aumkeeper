package render

import "time"

// AumSessionsView is the Aum sessions page (#950): the person's recent
// sessions in a sidebar, and the one they opened.
type AumSessionsView struct {
	// Unavailable: the sessions could not be loaded.
	Unavailable bool
	// Error is a message about the filter the person chose.
	Error string
	// Notice confirms what the person just did.
	Notice string
	// Status and Query are the filter in use.
	Status, Query string
	// Filters are the status choices, in order.
	Filters []AumSessionFilter
	// Sessions are the rows in the sidebar, newest first.
	Sessions []AumSessionRow
	// NextBefore, when set, is the before= value of the next page.
	NextBefore int64
	// AllOfBusiness is true for an owner or admin, who see everyone's.
	AllOfBusiness bool
	// Open is the session being shown, if any.
	Open *AumSessionDetail
	// Unseen counts the person's sessions that finished, failed or wait
	// for them since they last looked (#954): the sidebar badge.
	Unseen int
	// New is the new-session form; nil when sessions can't be started.
	New *AumNewSession
}

// AumNewSession is the form that starts a session from plain words (#969).
type AumNewSession struct {
	Key       string
	Job       string
	Error     string
	MaxLength int
}

// AumSessionFilter is one status choice in the sidebar.
type AumSessionFilter struct {
	Value, Label string
	Current      bool
}

// AumSessionRow is one session in the sidebar.
type AumSessionRow struct {
	ID         int64
	Title      string
	State      string // running, blocked, succeeded, failed, cancelled
	StateLabel string
	StepsDone  int
	StepsTotal int
	Created    time.Time
	Current    bool
	// New: it finished, failed or needs approval and the person has not
	// seen it yet (#954).
	New bool
}

// AumSessionDetail is the session that is open.
type AumSessionDetail struct {
	AumSessionRow
	Finished *time.Time
	Steps    []AumSessionStep
	// Live is true while the session runs; the page then checks for
	// changes. Signature is the state it was rendered with.
	Live      bool
	Signature string
	// Trail is the session's audit trail, oldest first.
	Trail            []AumSessionEvent
	TrailUnavailable bool
}

// AumSessionEvent is one entry of a session's audit trail.
type AumSessionEvent struct {
	At       time.Time
	Step     string
	Label    string
	Detail   string
	ByPerson bool
}

// AumSessionStep is one step of the open session.
type AumSessionStep struct {
	Ref        string
	Tool       string
	Approval   bool
	State      string
	StateLabel string
	Error      string
	Attempts   int
}
