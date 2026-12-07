package domain

import "time"

// Task statuses.
const (
	TaskTodo       = "todo"
	TaskInProgress = "in_progress"
	TaskDone       = "done"
)

// TaskPriorities lists the priorities, lowest first.
var TaskPriorities = []string{"low", "medium", "high", "critical"}

// Task is a piece of work, usually assigned to one staff member.
type Task struct {
	ID          int
	WorkspaceID int
	// StaffID is 0 when the task is unassigned.
	StaffID   int
	StaffName string // filled by list queries

	Title    string
	Notes    string
	Priority string
	Status   string
	// DueDate is a calendar day (midnight UTC), or nil for no due date.
	DueDate *time.Time

	CreatedBy   int
	CreatedAt   time.Time
	CompletedAt *time.Time
}

// Overdue reports whether an unfinished task's due date is before today.
// today is the current calendar day as midnight UTC.
func (t Task) Overdue(today time.Time) bool {
	return t.Status != TaskDone && t.DueDate != nil && t.DueDate.Before(today)
}
