package services

import (
	"context"
	"errors"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// UpdateTask changes an open task's title, notes, priority, due date,
// assignee and whether it needs checking. Field problems come back as
// TaskErrors; ErrTaskClosed if it is finished or cancelled.
func (s *TaskService) UpdateTask(ctx context.Context, t domain.Task) error {
	if t.WorkspaceID <= 0 || t.ID <= 0 {
		return ErrTaskNotFound
	}
	if t.Priority == "" {
		t.Priority = "medium"
	}
	t.Title = strings.Join(strings.Fields(t.Title), " ")
	t.Notes = strings.TrimSpace(t.Notes)
	if errs := taskFieldErrors(t); len(errs) > 0 {
		return errs
	}
	err := s.repo.Update(ctx, t.WorkspaceID, t.ID, t.StaffID, t.Title, t.Notes, t.Priority, t.DueDate, t.NeedsCheck)
	if errors.Is(err, repository.ErrStaffNotInWorkspace) {
		return TaskErrors{"staff": "That staff member was not found."}
	}
	return translateTaskErr(err)
}

// MayWork reports whether a signed-in user may start, finish, reopen or
// change issues on a task: owners and admins on any task, everyone else
// only on tasks assigned to their own staff record.
func (s *TaskService) MayWork(ctx context.Context, acct domain.Account, t domain.Task) (bool, error) {
	if acct.CanManageTeam() {
		return true, nil
	}
	if t.StaffID == 0 || acct.Workspace == nil {
		return false, nil
	}
	mine, err := s.MyStaffID(ctx, acct)
	return mine != 0 && mine == t.StaffID, err
}

// MyStaffID returns the signed-in user's staff record in their workspace,
// or 0 if they have none.
func (s *TaskService) MyStaffID(ctx context.Context, acct domain.Account) (int, error) {
	if acct.Workspace == nil {
		return 0, nil
	}
	return s.repo.StaffIDForUser(ctx, acct.Workspace.ID, acct.User.ID, acct.User.Email)
}
