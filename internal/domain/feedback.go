package domain

import "time"

// Feedback kinds.
const (
	FeedbackProblem = "problem"
	FeedbackIdea    = "idea"
	FeedbackPraise  = "praise"
)

// Feedback statuses, as the team works through it.
const (
	FeedbackNew      = "new"
	FeedbackPlanned  = "planned"
	FeedbackDone     = "done"
	FeedbackDeclined = "declined"
)

// Feedback is something a user told us from inside the app.
type Feedback struct {
	ID            int
	WorkspaceID   int
	WorkspaceName string
	UserID        int
	UserEmail     string
	Kind          string
	Message       string
	Page          string // the app path it was sent from
	UserAgent     string
	Status        string
	IssueURL      string // GitHub issue it became, if any
	TeamNote      string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}
