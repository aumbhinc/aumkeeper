package domain

import (
	"slices"
	"time"

	"aumkeeper/internal/routines"
)

// Routine statuses. A draft makes no rounds until an owner approves it.
const (
	RoutineDraft   = "draft"
	RoutineActive  = "active"
	RoutinePaused  = "paused"
	RoutineRemoved = "removed"
)

// Round statuses.
const (
	RoundOpen      = "open"
	RoundSubmitted = "submitted" // done, waiting for an owner or admin
	RoundDone      = "done"
	RoundMissed    = "missed" // the next one came due first
)

// Routine is one business's copy of a template (#1405).
type Routine struct {
	routines.Template
	ID           int
	WorkspaceID  int
	StaffID      int // 0 unless an owner or admin named someone
	StaffName    string
	Status       string
	StartsPaused bool
	MadeUntil    time.Time
}

// Reading is what a person recorded for one piece of proof.
type Reading struct {
	Label string   `json:"label"`
	Kind  string   `json:"kind"`
	Value *float64 `json:"value,omitempty"`
	Text  string   `json:"text,omitempty"`
	Out   bool     `json:"out,omitempty"` // outside its limits, or not possible
	// Why it could not be read, in the person's words. Then there is no
	// value: a made-up reading is worse than none.
	Why string `json:"why,omitempty"`
}

// Round is one time a routine came due.
type Round struct {
	ID, WorkspaceID, RoutineID        int
	OccursAt, DueAt                   time.Time
	Title, Category, Department, Role string
	StaffID                           int
	StaffName                         string
	Location, Priority                string
	Steps                             []string
	Proof                             []routines.Proof
	Approval                          bool
	Report                            string
	Event                             string // what it waits for, of routines.Events, or ""
	Basis, Qualified                  string
	ReportedBy, ReportedByStaff       int // who reported the event: user, staff
	Status                            string
	Readings                          []Reading
	OutOfRange                        bool
	Note                              string
	DoneByStaff, DoneByUser           int
	DoneByName                        string
	DoneAt                            *time.Time
	CheckedByName, CheckNote          string
	TaskID                            int
	HasPhoto                          bool
}

// Emergency reports whether somebody may be in danger: it was reported, and
// is one of routines.Emergencies.
func (r Round) Emergency() bool {
	return r.Report != "" && slices.Contains(routines.Emergencies, r.Event)
}

// Late reports whether the round was finished after it was due, or is
// still open past then.
func (r Round) Late(now time.Time) bool {
	if r.DoneAt != nil {
		return r.DoneAt.After(r.DueAt)
	}
	return r.Status == RoundOpen && now.After(r.DueAt)
}

// RoundPerson is what one person finished. Missed rounds are not here:
// they belong to the shift, not to whoever happened to be working.
type RoundPerson struct {
	Name       string
	Done, Late int
	Hours      float64 // clocked in the same period
}
