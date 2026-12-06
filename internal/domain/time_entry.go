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
