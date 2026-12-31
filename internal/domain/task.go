package domain

import "time"

// Task statuses.
const (
	TaskTodo       = "todo"
	TaskInProgress = "in_progress"
	// TaskSubmitted is work the person says is done, waiting for an owner
	// or admin to check it (only tasks that need checking).
	TaskSubmitted = "submitted"
	TaskDone      = "done"
	// TaskCancelled is work that was legitimately called off. Cancelled
	// tasks never count for or against anyone's performance.
	TaskCancelled = "cancelled"
)

// Task kinds.
const (
	TaskKindMaintenance = "maintenance"
	TaskKindWork        = "work"
	TaskKindTraining    = "training" // assigned under an improvement plan
)

// TaskPriorities lists the priorities, lowest first.
var TaskPriorities = []string{"low", "medium", "high", "critical"}

// Task is a piece of work, usually assigned to one staff member.
type Task struct {
	ID          int
	WorkspaceID int
	// PickupOrderID links an automatically created pickup task to its order.
	PickupOrderID int
	// StaffID is 0 when the task is unassigned.
	StaffID   int
	StaffName string // filled by list queries

	Title    string
	Notes    string
	Priority string
	Status   string
	// DueDate is a calendar day (midnight UTC), or nil for no due date.
	DueDate *time.Time

	// Kind is one of the task kinds above ("" means work).
	Kind string
	// PlanID links a training task to its improvement plan (0 for none).
	PlanID int
	// CancelReason says why a cancelled task was called off.
	CancelReason string

	CreatedBy   int
	CreatedAt   time.Time
	CompletedAt *time.Time

	// NeedsCheck means "done" goes to an owner or admin first. CheckNote
	// says why work was sent back (kept until the next check).
	NeedsCheck  bool
	SubmittedAt *time.Time
	CheckNote   string

	// Repeat is how often the task comes back (TaskRepeat*); "" for once.
	// Finishing or cancelling it creates the next one.
	Repeat string
	// RepeatDay is the day of the month a monthly task repeats on, kept when
	// a short month moved its due date (31 on a task due Feb 28). 0 means the
	// day of its due date.
	RepeatDay int
}

// Waiting reports whether the task is done but waiting to be checked.
func (t Task) Waiting() bool { return t.Status == TaskSubmitted }

// SentBack reports whether checked work was returned to be redone.
func (t Task) SentBack() bool { return t.Status == TaskInProgress && t.CheckNote != "" }

// Open reports whether the task still needs doing.
func (t Task) Open() bool {
	return t.Status == TaskTodo || t.Status == TaskInProgress
}

// Overdue reports whether an unfinished task's due date is before today.
// today is the current calendar day as midnight UTC. Done and cancelled
// tasks are never overdue.
func (t Task) Overdue(today time.Time) bool {
	return t.Open() && t.DueDate != nil && t.DueDate.Before(today)
}

// TaskIssue is a piece of work tracked under a task.
type TaskIssue struct {
	ID       int
	TaskID   int
	Title    string
	Resolved bool
}

// TaskMedia is a photo, video or link that shows how to do a task.
type TaskMedia struct {
	ID          int
	WorkspaceID int
	TaskID      int
	Kind        string // MediaPhoto, MediaVideo or MediaLink
	Title       string
	URL         string // links only
	ContentType string // photos and videos
	Size        int    // bytes, photos and videos
	CreatedBy   int
	CreatedAt   time.Time
}

// Task media kinds.
const (
	MediaPhoto = "photo"
	MediaVideo = "video"
	MediaLink  = "link"
)
