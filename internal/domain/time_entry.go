package domain

import "time"

// TimeEntry is one shift on the time clock. ClockOut is nil while the
// staff member is still clocked in.
type TimeEntry struct {
	ID        int
	StaffID   int
	StaffName string // filled by queries that join staff; empty otherwise
	ClockIn   time.Time
	ClockOut  *time.Time
	// Version increases on every change; a form carries it so a stale or
	// repeated submission is refused (#428).
	Version int
	// Reviewed is set once a manager has checked the shift for payroll.
	Reviewed bool
}

// Open reports whether the shift has not been clocked out yet.
func (e TimeEntry) Open() bool { return e.ClockOut == nil }

// Duration is the shift length so far (until now for an open shift).
func (e TimeEntry) Duration(now time.Time) time.Duration {
	end := now
	if e.ClockOut != nil {
		end = *e.ClockOut
	}
	if end.Before(e.ClockIn) {
		return 0
	}
	return end.Sub(e.ClockIn)
}

// Time entry change kinds.
const (
	ShiftAdded     = "added"
	ShiftCorrected = "corrected"
	ShiftReviewed  = "reviewed"
)

// TimeEntryChange is a manager's action on a shift. For a correction,
// OldClockIn and OldClockOut are the times before it; the first
// correction's are the employee's original punches.
type TimeEntryChange struct {
	Kind        string
	OldClockIn  *time.Time
	OldClockOut *time.Time
	NewClockIn  time.Time
	NewClockOut *time.Time
	Reason      string
	ActorEmail  string
	At          time.Time
}
