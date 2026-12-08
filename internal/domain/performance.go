package domain

import (
	"math"
	"time"
)

// Performance categories a manager rates on each reviewed task.
const (
	CategoryCompletion  = "completion"
	CategoryQuality     = "quality"
	CategoryTimeliness  = "timeliness"
	CategoryConsistency = "consistency"
	CategoryTraining    = "training"
)

// RatingCategory describes one performance category.
type RatingCategory struct {
	Key      string
	Label    string
	Question string
	// Optional categories may be marked "not applicable".
	Optional bool
}

// RatingCategories lists the categories in the order they are shown.
var RatingCategories = []RatingCategory{
	{CategoryCompletion, "Task completion", "Completed the assigned work", false},
	{CategoryQuality, "Work quality", "Quality and accuracy of the work", false},
	{CategoryTimeliness, "Time management", "Completed the task on time", false},
	{CategoryConsistency, "Consistency", "Maintained the expected standards", false},
	{CategoryTraining, "Training", "Followed training instructions", true},
}

// Rating thresholds.
const (
	// LowRating: an overall rating below this needs improvement.
	LowRating = 3.0
	// TopRating: a staff average at or above this can be a top performer.
	TopRating = 4.0
)

// TaskReview is a manager's evaluation of one finished task. The staff,
// job and task fields are copies taken when the review was saved.
type TaskReview struct {
	ID          int
	WorkspaceID int
	TaskID      int // 0 once the task is deleted
	StaffID     int // 0 once the staff member is deleted

	StaffName   string
	JobRole     string
	TaskTitle   string
	TaskKind    string
	DueDate     *time.Time
	CompletedAt *time.Time
	// OnTime is nil when the task had no due date.
	OnTime *bool

	// Category ratings, 1-5. Training is 0 when it did not apply.
	Completion  int
	Quality     int
	Timeliness  int
	Consistency int
	Training    int
	// Overall is the average of the categories rated.
	Overall float64
	Comment string

	ReviewerID   int
	ReviewerName string
	ReviewedAt   time.Time
	UpdatedAt    time.Time

	// Kind is ReviewKindTask (a finished task) or ReviewKindTeammate (a
	// person's work in general; no task, one a day per rater).
	Kind string
	// ByManager is set when the rater was an owner or admin.
	ByManager bool
	// RatedOn is the business day of a teammate rating.
	RatedOn *time.Time
}

// Review kinds.
const (
	ReviewKindTask     = "task"
	ReviewKindTeammate = "teammate"
)

// Ratings returns the category ratings keyed by category.
func (r TaskReview) Ratings() map[string]int {
	return map[string]int{
		CategoryCompletion:  r.Completion,
		CategoryQuality:     r.Quality,
		CategoryTimeliness:  r.Timeliness,
		CategoryConsistency: r.Consistency,
		CategoryTraining:    r.Training,
	}
}

// OverallRating averages the rated categories (zeros are "not rated"),
// rounded to two decimals. It returns 0 when nothing is rated.
func OverallRating(ratings ...int) float64 {
	sum, n := 0, 0
	for _, v := range ratings {
		if v > 0 {
			sum += v
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return math.Round(float64(sum)/float64(n)*100) / 100
}

// StaffFeedback is a manager's comment on a staff member.
type StaffFeedback struct {
	ID         int
	StaffID    int
	AuthorName string
	Body       string
	CreatedAt  time.Time
}

// Improvement plan statuses.
const (
	PlanOpen   = "open"
	PlanClosed = "closed"
)

// ImprovementPlan is support for a staff member after a low rating:
// notes, extra training tasks and training materials.
type ImprovementPlan struct {
	ID          int
	WorkspaceID int
	StaffID     int
	Notes       string
	Status      string
	Outcome     string
	// Baseline is the average rating in the 90 days before the plan
	// (nil when there were no reviews).
	Baseline        *float64
	BaselineReviews int
	CreatedByName   string
	CreatedAt       time.Time
	ClosedAt        *time.Time

	// Filled by list queries.
	Training  []Task
	Resources []PlanResource
	// After is the average rating of reviews since the plan opened.
	After        *float64
	AfterReviews int
}

// TrainingDone counts finished training tasks; cancelled ones are left
// out of both counts.
func (p ImprovementPlan) TrainingDone() (done, total int) {
	for _, t := range p.Training {
		if t.Status == TaskCancelled {
			continue
		}
		total++
		if t.Status == TaskDone {
			done++
		}
	}
	return done, total
}

// Plan resource kinds.
const (
	ResourceVideo = "video"
	ResourcePhoto = "photo"
	ResourceLink  = "link"
)

// PlanResource is a training video, photo or link on an improvement plan.
type PlanResource struct {
	ID        int
	PlanID    int
	Kind      string
	Title     string
	URL       string // links and videos
	HasImage  bool   // uploaded photos
	CreatedAt time.Time
}

// StaffTaskCounts are one staff member's task numbers in a period.
// Cancelled tasks are counted only in Cancelled; unassigned tasks are not
// counted for anyone.
type StaffTaskCounts struct {
	StaffID   int
	Assigned  int // not cancelled
	Completed int
	Pending   int // open and not overdue
	Overdue   int
	Cancelled int
	// WithDue counts completed tasks that had a due date; OnTime those
	// finished on or before it.
	WithDue int
	OnTime  int
}

// CompletionPercent is completed / assigned, or -1 with nothing assigned.
func (c StaffTaskCounts) CompletionPercent() int {
	if c.Assigned == 0 {
		return -1
	}
	return int(math.Round(float64(c.Completed) * 100 / float64(c.Assigned)))
}

// StaffRatingStats averages one staff member's submitted reviews.
type StaffRatingStats struct {
	StaffID int
	Reviews int
	Overall float64
	// Category averages. TrainingReviews counts reviews that rated
	// training (Training is 0 when none did).
	Completion      float64
	Quality         float64
	Timeliness      float64
	Consistency     float64
	Training        float64
	TrainingReviews int
}

// TrendPoint is one week or month of a trend.
type TrendPoint struct {
	Start time.Time // first day of the bucket, midnight UTC
	// Reviews and their average overall rating.
	Reviews int
	Average float64
	// Tasks due (or created, without a due date) in the bucket, not
	// cancelled, and how many of those are done.
	Assigned  int
	Completed int
}
