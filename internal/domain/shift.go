package domain

import "time"

// Shift is one scheduled shift: who works, from when to when.
type Shift struct {
	ID, WorkspaceID, StaffID int
	StaffName                string
	Start, End               time.Time
	Position, Notes          string
	Published                bool
}

// Hours is the shift's length in hours.
func (s Shift) Hours() float64 { return s.End.Sub(s.Start).Hours() }

// Overlaps reports whether two shifts share any time.
func (s Shift) Overlaps(o Shift) bool { return s.Start.Before(o.End) && o.Start.Before(s.End) }

// SchedulePublication records a manager publishing a week (#429).
type SchedulePublication struct {
	WeekStart    time.Time
	PublishedAt  time.Time
	ActorEmail   string
	Shifts       int
	Acknowledged []string // warnings published as they were
}
