package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Task limits.
const (
	TaskTitleMax = 200
	TaskNotesMax = 2000
	// TaskDoneWindow is how long finished tasks stay on the staff page.
	TaskDoneWindow = 7 * 24 * time.Hour
)

// ErrTaskNotFound is returned for a task that is not in the workspace.
var ErrTaskNotFound = errors.New("task not found")

// ErrTaskClosed is returned for a change that does not apply to a done or
// cancelled task (for example finishing a cancelled task).
var ErrTaskClosed = errors.New("task is closed")

// TaskCancelReasonMax limits the reason given for cancelling a task.
const TaskCancelReasonMax = 300

// TaskErrors maps form field names to messages.
type TaskErrors map[string]string

func (e TaskErrors) Error() string { return "task is not valid" }

// TaskService creates and moves tasks.
type TaskService struct {
	repo  repository.TaskRepository
	media repository.TaskMediaRepository // optional: photos, videos, links
	now   func() time.Time
}

func NewTaskService(repo repository.TaskRepository) *TaskService {
	return &TaskService{repo: repo, now: time.Now}
}

// CreateTask validates and saves t. Problems with the form are returned as
// TaskErrors.
// TaskFieldErrors checks a new task's title, notes, priority and assignee
// the way CreateTask does, without saving it: forms use it to report
// every problem at once.
func TaskFieldErrors(t domain.Task) TaskErrors {
	t.Title = strings.Join(strings.Fields(t.Title), " ")
	t.Notes = strings.TrimSpace(t.Notes)
	if t.Priority == "" {
		t.Priority = "medium"
	}
	return taskFieldErrors(t)
}

func taskFieldErrors(t domain.Task) TaskErrors {
	errs := TaskErrors{}
	switch {
	case t.Title == "":
		errs["title"] = "Enter what needs to be done."
	case utf8.RuneCountInString(t.Title) > TaskTitleMax:
		errs["title"] = fmt.Sprintf("Keep the title under %d characters.", TaskTitleMax)
	}
	if utf8.RuneCountInString(t.Notes) > TaskNotesMax {
		errs["notes"] = fmt.Sprintf("Keep notes under %d characters.", TaskNotesMax)
	}
	if !slices.Contains(domain.TaskPriorities, t.Priority) {
		errs["priority"] = "Choose a priority."
	}
	if t.StaffID < 0 {
		errs["staff"] = "Choose a staff member."
	}
	if !domain.ValidTaskRepeat(t.Repeat) {
		errs["repeat"] = "Choose how often it repeats."
	}
	return errs
}

func (s *TaskService) CreateTask(ctx context.Context, t domain.Task) (domain.Task, error) {
	if t.WorkspaceID <= 0 {
		return domain.Task{}, ErrNoWorkspace
	}
	t.Title = strings.Join(strings.Fields(t.Title), " ")
	t.Notes = strings.TrimSpace(t.Notes)
	if t.Priority == "" {
		t.Priority = "medium"
	}
	t.Status = domain.TaskTodo

	errs := taskFieldErrors(t)
	switch t.Kind {
	case "":
		t.Kind = domain.TaskKindWork
	case domain.TaskKindWork, domain.TaskKindTraining, domain.TaskKindMaintenance:
	default:
		errs["form"] = "Unknown kind of task."
	}
	if len(errs) > 0 {
		return domain.Task{}, errs
	}

	created, err := s.repo.Create(ctx, t)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Task{}, TaskErrors{"staff": "That staff member was not found."}
	}
	return created, err
}

// ListTasks returns a workspace's tasks matching f.
func (s *TaskService) ListTasks(ctx context.Context, workspaceID int, f repository.TaskFilter) ([]domain.Task, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID, f)
}

func (s *TaskService) TaskIssues(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskIssue, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.IssuesFor(ctx, workspaceID, taskIDs)
}

func (s *TaskService) AddTaskIssue(ctx context.Context, workspaceID, taskID int, title string) error {
	if workspaceID <= 0 || taskID <= 0 {
		return ErrTaskNotFound
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" || utf8.RuneCountInString(title) > TaskTitleMax {
		return ErrInvalidInput
	}
	return translateTaskErr(s.repo.AddIssue(ctx, workspaceID, taskID, title))
}

func (s *TaskService) SetTaskIssueResolved(ctx context.Context, workspaceID, taskID, issueID int, resolved bool) error {
	if workspaceID <= 0 || taskID <= 0 || issueID <= 0 {
		return ErrTaskNotFound
	}
	return translateTaskErr(s.repo.SetIssueResolved(ctx, workspaceID, taskID, issueID, resolved))
}

// DeleteTaskIssue removes an issue added by mistake while the task is open.
func (s *TaskService) DeleteTaskIssue(ctx context.Context, workspaceID, taskID, issueID int) error {
	if workspaceID <= 0 || taskID <= 0 || issueID <= 0 {
		return ErrTaskNotFound
	}
	return translateTaskErr(s.repo.DeleteIssue(ctx, workspaceID, taskID, issueID))
}

// RecentTasks returns unfinished tasks plus those finished in the last
// TaskDoneWindow, for the staff page.
func (s *TaskService) RecentTasks(ctx context.Context, workspaceID int) ([]domain.Task, error) {
	return s.ListTasks(ctx, workspaceID, repository.TaskFilter{DoneSince: s.now().Add(-TaskDoneWindow)})
}

// Task actions, as sent by the task buttons.
const (
	TaskActionStart  = "start"
	TaskActionDone   = "done"
	TaskActionReopen = "reopen"
)

// ApplyAction starts, finishes or reopens a task.
func (s *TaskService) ApplyAction(ctx context.Context, workspaceID, id int, action string) error {
	status, ok := map[string]string{
		TaskActionStart:  domain.TaskInProgress,
		TaskActionDone:   domain.TaskDone,
		TaskActionReopen: domain.TaskTodo,
	}[action]
	if !ok {
		return ErrInvalidInput
	}
	if workspaceID <= 0 || id <= 0 {
		return ErrTaskNotFound
	}
	if err := s.repo.SetStatus(ctx, workspaceID, id, status, s.now()); err != nil {
		return translateTaskErr(err)
	}
	if status == domain.TaskDone {
		s.spawnRepeat(ctx, workspaceID, id)
	}
	return nil
}

// CancelTask calls off an unfinished task. Cancelled tasks are left out of
// performance numbers, so nobody is penalised for them.
func (s *TaskService) CancelTask(ctx context.Context, workspaceID, id int, reason string) error {
	if workspaceID <= 0 || id <= 0 {
		return ErrTaskNotFound
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if utf8.RuneCountInString(reason) > TaskCancelReasonMax {
		reason = string([]rune(reason)[:TaskCancelReasonMax])
	}
	if err := s.repo.Cancel(ctx, workspaceID, id, reason, s.now()); err != nil {
		return translateTaskErr(err)
	}
	s.spawnRepeat(ctx, workspaceID, id)
	return nil
}

// GetTask returns one task in the workspace.
func (s *TaskService) GetTask(ctx context.Context, workspaceID, id int) (domain.Task, error) {
	if workspaceID <= 0 || id <= 0 {
		return domain.Task{}, ErrTaskNotFound
	}
	t, err := s.repo.Get(ctx, workspaceID, id)
	return t, translateTaskErr(err)
}

// DeleteTask removes a task.
func (s *TaskService) DeleteTask(ctx context.Context, workspaceID, id int) error {
	if workspaceID <= 0 || id <= 0 {
		return ErrTaskNotFound
	}
	return translateTaskErr(s.repo.Delete(ctx, workspaceID, id))
}

func translateTaskErr(err error) error {
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ErrTaskNotFound
	case errors.Is(err, repository.ErrTaskClosed):
		return ErrTaskClosed
	}
	return err
}

// CheckTask approves work waiting to be checked, or sends it back with a
// note saying what to fix (a note is required to send back).
func (s *TaskService) CheckTask(ctx context.Context, workspaceID, id int, approve bool, note string, by domain.User) error {
	if workspaceID <= 0 || id <= 0 {
		return ErrTaskNotFound
	}
	note = strings.TrimSpace(note)
	if !approve && note == "" {
		return ErrInvalidInput
	}
	if utf8.RuneCountInString(note) > 500 {
		note = string([]rune(note)[:500])
	}
	if err := s.repo.Check(ctx, workspaceID, id, approve, note, by.ID, s.now()); err != nil {
		return translateTaskErr(err)
	}
	if approve {
		s.spawnRepeat(ctx, workspaceID, id)
	}
	return nil
}

// Projects is optional for task stores without project support.
func (s *TaskService) Projects() repository.TaskProjects {
	p, _ := s.repo.(repository.TaskProjects)
	return p
}
