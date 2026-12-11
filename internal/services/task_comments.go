package services

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// TaskCommentMax is the longest comment, in characters.
const TaskCommentMax = 1000

// TaskBulkMax caps how many tasks one bulk action changes.
const TaskBulkMax = 200

// TaskComments returns the comments on the given tasks, oldest first.
func (s *TaskService) TaskComments(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskComment, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.CommentsFor(ctx, workspaceID, taskIDs)
}

// AddTaskComment adds a comment from the signed-in user. ErrInvalidInput
// for an empty or too-long comment.
func (s *TaskService) AddTaskComment(ctx context.Context, acct domain.Account, taskID int, body string) error {
	if acct.Workspace == nil || taskID <= 0 {
		return ErrTaskNotFound
	}
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > TaskCommentMax {
		return ErrInvalidInput
	}
	author := strings.TrimSpace(acct.User.FullName)
	if author == "" {
		author = acct.User.Email
	}
	return translateTaskErr(s.repo.AddComment(ctx, acct.Workspace.ID, taskID, acct.User.ID, author, body))
}

// AssignTasks reassigns the open tasks among ids to staffID (0 unassigns)
// and returns how many changed.
func (s *TaskService) AssignTasks(ctx context.Context, workspaceID int, ids []int, staffID int) (int, error) {
	if workspaceID <= 0 {
		return 0, ErrNoWorkspace
	}
	if len(ids) == 0 || len(ids) > TaskBulkMax || staffID < 0 {
		return 0, ErrInvalidInput
	}
	n, err := s.repo.AssignMany(ctx, workspaceID, ids, staffID)
	if errors.Is(err, repository.ErrStaffNotInWorkspace) {
		return 0, ErrTaskNotFound
	}
	return n, err
}

// CancelTasks cancels each open task among ids with one reason and returns
// how many were cancelled. Finished or missing tasks are skipped.
func (s *TaskService) CancelTasks(ctx context.Context, workspaceID int, ids []int, reason string) (int, error) {
	if workspaceID <= 0 {
		return 0, ErrNoWorkspace
	}
	if len(ids) == 0 || len(ids) > TaskBulkMax {
		return 0, ErrInvalidInput
	}
	n := 0
	for _, id := range ids {
		switch err := s.CancelTask(ctx, workspaceID, id, reason); {
		case err == nil:
			n++
		case errors.Is(err, ErrTaskNotFound), errors.Is(err, ErrTaskClosed):
		default:
			return n, err
		}
	}
	return n, nil
}
