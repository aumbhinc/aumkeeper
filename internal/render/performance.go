package render

import (
	"math"
	"strings"
)

// PerformanceView is everything the performance pages render: the
// dashboard, a staff scorecard and the review form.
type PerformanceView struct {
	Unavailable bool
	// Forbidden is set when the page is for owners and admins only.
	Forbidden bool
	// Team is the "rate your team" page for staff who aren't owners or
	// admins (they can rate teammates and see their own scorecard).
	Team   *PerfTeam
	Notice string
	Error  string

	// Filters.
	Period       string // day, week, month, all, custom
	From, To     string // YYYY-MM-DD, custom range
	PeriodLabel  string
	Periods      []ReportPreset
	Role         string
	Roles        []string
	FilterErrors map[string]string
	// Query is the current filters as a query string ("period=week"), for
	// links that keep them.
	Query string

	// Dashboard.
	KPIs           []PerfKPI
	Top            []PerfPerson
	Needs          []PerfPerson
	Improvers      []PerfPerson
	Decliners      []PerfPerson
	Leaderboard    []PerfPerson
	Comparison     []PerfPerson // rated people, best first
	AwaitingReview int
	WeeklyRating   []PerfBar
	MonthlyRating  []PerfBar
	WeeklyTasks    []PerfBar
	MonthlyTasks   []PerfBar

	Card   *PerfScorecard
	Review *PerfReviewForm
}

// PerfKPI is one headline number.
type PerfKPI struct {
	Label string
	Value string
	Sub   string
	Tone  string // "", "good", "warn", "bad"
}

// PerfPerson is one staff member in a list.
type PerfPerson struct {
	ID       int
	Name     string
	Initials string
	Role     string
	PhotoURL string
	Inactive bool
	Href     string

	Rank      int
	Rated     bool
	Rating    string // "4.3"
	RatingPct int    // rating / 5 as a percentage, for bars
	Reviews   int

	Assigned, Completed, Pending, Overdue, Cancelled int
	Completion                                       string // "85%" or "—"
	CompletionPct                                    int
	OnTime                                           string // "9 of 10 on time" or ""

	Change    string // "▲ 0.4" or ""
	Up, Down  bool
	Reasons   []string
	OpenPlans int
}

// PerfBar is one bar of a trend chart. Pct is the main bar's height;
// Pct2, when set, is a second bar (for example completed tasks).
type PerfBar struct {
	Label string
	Value string
	Title string
	Pct   int
	Pct2  int
	Empty bool
	Low   bool
}

// PerfScorecard is one staff member's profile.
type PerfScorecard struct {
	Person     PerfPerson
	KPIs       []PerfKPI
	Categories []PerfCategory

	WeeklyRating  []PerfBar
	MonthlyRating []PerfBar
	WeeklyTasks   []PerfBar

	Reviews     []PerfReviewRow
	ReviewsMax  int
	Awaiting    []PerfAwaiting
	Feedback    []PerfFeedbackRow
	Plans       []PerfPlanRow
	HasOpenPlan bool

	// Forms after an error.
	Errors       map[string]string
	FeedbackText string
	PlanNotes    string
	// PlanSuggested is set when the latest review is low and no plan is
	// open, to prompt the manager.
	PlanSuggested bool
	Next          string
	// Self is set when people see their own scorecard: no manager tools,
	// and teammates' ratings are anonymous.
	Self bool
	// CanRate is set when the viewer may rate this person.
	CanRate bool
}

// PerfTeam is what a team member can rate.
type PerfTeam struct {
	// Mine links to the viewer's own scorecards.
	Mine      []PerfTeamPerson
	Teammates []PerfTeamPerson
	Tasks     []PerfRateTask
	// Linked is false when no staff record has the viewer's email, so
	// they have no scorecard of their own.
	Linked bool
	Days   int // how far back Tasks looks
}

// PerfTeamPerson is a staff member on the team page.
type PerfTeamPerson struct {
	ID       int
	Name     string
	Role     string
	Initials string
	PhotoURL string
}

// PerfRateTask is a teammate's finished task the viewer can rate.
type PerfRateTask struct {
	ID       int
	Title    string
	Staff    string
	Done     string
	Training bool
}

// PerfCategory is a category average on the scorecard.
type PerfCategory struct {
	Key      string
	Label    string
	Question string
	Rated    bool
	Value    string // "4.2"
	Pct      int
	Low      bool
	Count    int
}

// PerfReviewRow is one past review.
type PerfReviewRow struct {
	TaskID     int
	Title      string
	Training   bool
	Date       string
	Reviewer   string
	Comment    string
	Overall    string
	OverallPct int
	Low        bool
	// Position and Name are as they were when the review was saved.
	Position string
	Name     string
	OnTime   string // "On time", "Late" or ""
	Scores   []PerfScore
	CanEdit  bool
	// EditURL opens the viewer's own rating to change it.
	EditURL string
	// Teammate is set for a rating of the person's work in general.
	Teammate bool
}

// PerfScore is one category's rating in a review.
type PerfScore struct {
	Label string
	Value int // 0 means not applicable
}

// PerfAwaiting is a finished task waiting for a review.
type PerfAwaiting struct {
	ID       int
	Title    string
	Done     string
	Training bool
}

// PerfFeedbackRow is one manager comment.
type PerfFeedbackRow struct {
	Author string
	When   string
	Body   string
}

// PerfPlanRow is an improvement plan.
type PerfPlanRow struct {
	ID      int
	Open    bool
	Notes   string
	Outcome string
	Opened  string
	Closed  string
	By      string

	Baseline        string // "2.4" or ""
	BaselineReviews int
	After           string
	AfterReviews    int
	Result          string // "▲ 0.8 since the plan started"
	Up, Down        bool

	TrainingDone, TrainingTotal int
	TrainingPct                 int
	Training                    []TaskRow
	Resources                   []PerfResourceRow
}

// PerfResourceRow is a training video, photo or link.
type PerfResourceRow struct {
	ID       int
	Kind     string
	Title    string
	URL      string
	ImageURL string
}

// PerfReviewForm is the rate-a-task page.
type PerfReviewForm struct {
	TaskID    int
	TaskTitle string
	TaskNotes string
	Training  bool
	StaffID   int
	StaffName string
	Role      string
	Completed string
	Due       string
	OnTime    string
	// Teammate is set when rating a person's work in general (no task);
	// Action is where the form posts.
	Teammate bool
	Action   string
	// Existing is set when the rater already rated this; the form then
	// replaces their rating.
	Existing   bool
	Categories []PerfRatingInput
	Comment    string
	Errors     map[string]string
	Next       string
	// Blocked explains why the task can't be rated (not done, unassigned).
	Blocked string
}

// PerfRatingInput is one category on the review form.
type PerfRatingInput struct {
	Key      string
	Label    string
	Question string
	Optional bool
	Value    int
}

// Stars draws a rating out of five as filled and empty stars, rounding
// to the nearest whole star: 3.6 → "★★★★☆".
func Stars(v float64) string {
	n := int(math.Round(v))
	n = max(0, min(5, n))
	return strings.Repeat("★", n) + strings.Repeat("☆", 5-n)
}

// StarChoices are the values offered for a rating, best first.
func StarChoices() []int { return []int{5, 4, 3, 2, 1} }
