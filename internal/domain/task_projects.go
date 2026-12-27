package domain

type TaskMilestone struct {
	CompletedMilestones, MilestoneCount int
	ProjectID, ID                       int
	Project, Target, Title, Due         string
	Done, Total                         int
	TaskIDs                             []int
	Overdue                             bool
}
