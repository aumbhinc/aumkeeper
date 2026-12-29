package domain

type TaskMilestone struct {
	CompletedMilestones, MilestoneCount int
	ProjectID, ID                       int
	Project, Target, Title, Due         string
	Done, Total                         int
	TaskIDs                             []int
	Overdue                             bool
	// NewTasks are the titles to add under a new milestone, in order.
	NewTasks  []string
	CreatedBy int
}
