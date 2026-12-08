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

// TaskErrors maps form field names to messages.
type TaskErrors map[string]string

func (e TaskErrors) Error() string { return "task is not valid" }

// TaskService creates and moves tasks.
type TaskService struct {
	repo repository.TaskRepository
	now  func() time.Time
}

func NewTaskService(repo repository.TaskRepository) *TaskService {
	return &TaskService{repo: repo, now: time.Now}
}

// CreateTask validates and saves t. Problems with the form are returned as
// TaskErrors.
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
	return translateTaskErr(s.repo.SetStatus(ctx, workspaceID, id, status, s.now()))
}

// DeleteTask removes a task.
func (s *TaskService) DeleteTask(ctx context.Context, workspaceID, id int) error {
	if workspaceID <= 0 || id <= 0 {
		return ErrTaskNotFound
	}
	return translateTaskErr(s.repo.Delete(ctx, workspaceID, id))
}

func translateTaskErr(err error) error {
	if errors.Is(err, repository.ErrNotFound) {
		return ErrTaskNotFound
	}
	return err
}
