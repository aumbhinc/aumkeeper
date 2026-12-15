package domain

import "time"

// Launch decisions recorded at the weekly review after day seven.
const (
	LaunchContinue = "continue"
	LaunchChange   = "change"
	LaunchStop     = "stop"
)

// ValidLaunchDecision reports whether d is one of the three decisions.
func ValidLaunchDecision(d string) bool {
	return d == LaunchContinue || d == LaunchChange || d == LaunchStop
}

// LaunchDays is the length of the guided launch.
const LaunchDays = 7

// LaunchGuide is one workspace's seven-day launch. Its steps are ordinary
// tasks on the task board, linked by LaunchStep.
type LaunchGuide struct {
	ID          int
	WorkspaceID int
	// StartDate is the first business day (midnight UTC carrying a local
	// calendar date, like Task.DueDate).
	StartDate time.Time
	// Outcome, Decision and DecisionNote are set once, at the weekly
	// review. Decision is "" until then.
	Outcome      string
	Decision     string
	DecisionNote string
	ReviewedAt   *time.Time
	// ReviewTaskID is the follow-up task made for a continue or change
	// decision (0 for none).
	ReviewTaskID int
}

// Reviewed reports whether the weekly review decision was recorded.
func (g LaunchGuide) Reviewed() bool { return g.Decision != "" }

// LaunchStep is the task behind one day of a guide.
type LaunchStep struct {
	Day    int
	TaskID int
	Status string // task status
	Notes  string // task notes: the member's own notes for the day
	Due    *time.Time
}

// Done reports whether the day's task is finished.
func (s LaunchStep) Done() bool { return s.Status == TaskDone }

// LaunchStepInfo is the fixed guidance for one day.
type LaunchStepInfo struct {
	Day   int
	Key   string
	Title string
	// Task is what to do today; Prompt is what to write in the notes.
	Task   string
	Prompt string
	// Link is an existing page that helps, or "".
	Link      string
	LinkLabel string
}

// LaunchSteps are the seven days, in order. Nothing here sends a message:
// outreach is drafted and sent by the member.
var LaunchSteps = [LaunchDays]LaunchStepInfo{
	{1, "audience", "Choose your audience", "Name the one group of people you want as your first buyers.", "Who are they, where do they spend time, and what problem do you solve for them?", "/tools/business-plan-generator", "Business plan tool"},
	{2, "promise", "Write your promise", "Write one sentence that says what you offer, to whom, and why it is worth buying.", "Your one-sentence promise, and the proof you can show.", "", ""},
	{3, "sample", "Make a sample", "Make a sample, photo or small trial that a buyer can see or try.", "What you made and what a buyer will see.", "/products", "Products"},
	{4, "feedback", "Ask for buyer feedback", "Show the sample to at least three people in your audience and ask what they would change. Write your own messages and send them yourself; AumKeeper never sends outreach for you.", "Who you asked and what each person said.", "/customers", "Customers"},
	{5, "revision", "Revise your offer", "Change the sample or the promise using what you heard.", "What you changed, and what you chose not to change.", "", ""},
	{6, "price", "Test one price", "Offer the revised version at one price to the people who gave feedback. Send the offer yourself.", "The price, who you offered it to, and their answers.", "", ""},
	{7, "results", "Record your results", "Count what happened this week: people reached, replies, orders and what you learned.", "Your results in numbers, and what surprised you.", "/orders", "Orders"},
}

// LaunchDueDate is the due date of a day: day 1 is the start date.
func LaunchDueDate(start time.Time, day int) time.Time {
	return start.AddDate(0, 0, day-1)
}
