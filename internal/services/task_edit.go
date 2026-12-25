package services

import (
	"context"
	"errors"
	"log"
	"strings"

	"aumkeeper/internal/config"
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
	err := s.repo.Update(ctx, t)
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
	if acct.IsStore() {
		return acct.StoreStaffID, nil
	}
	return s.repo.StaffIDForUser(ctx, acct.Workspace.ID, acct.User.ID, acct.User.Email)
}

// spawnRepeat creates the next occurrence once a repeating task is done or
// cancelled. A failure is logged and does not undo the change that
// finished the task: the owner can add the next one by hand.
func (s *TaskService) spawnRepeat(ctx context.Context, workspaceID, id int) {
	t, err := s.repo.Get(ctx, workspaceID, id)
	if err != nil || t.Repeat == "" || (t.Status != domain.TaskDone && t.Status != domain.TaskCancelled) {
		if err != nil {
			log.Printf("❌ repeating task %d: %v", id, err)
		}
		return
	}
	// The business's today, not the server's: in the evening west of UTC the
	// server is already on tomorrow.
	today := config.BusinessDate(s.now(), config.BusinessLocation(ctx, config.Location()))
	due, day, ok := domain.NextTaskDue(t.DueDate, t.Repeat, t.RepeatDay, today)
	if !ok {
		return
	}
	if _, err := s.repo.SpawnNext(ctx, workspaceID, id, due, day); err != nil {
		log.Printf("❌ repeating task %d: %v", id, err)
	}
}
