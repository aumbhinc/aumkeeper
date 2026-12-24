package repository

import (
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// Work handed in on time stays on time when the owner checks it later: the
// completion date is the day the person finished, not the day it was checked.
func TestCheckedTaskIsDatedWhenTheWorkWasHandedIn(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	ws := newWorkspace(t, ctx, pool, "owner@example.com")
	var staffID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, employee_code, first_name, last_name, job_role, email, status)
		VALUES ($1,'E1','Ann','Lee','cook','ann@example.com','active') RETURNING id`, ws.ID).Scan(&staffID); err != nil {
		t.Fatal(err)
	}
	repo := NewTaskRepository(New(pool))
	due := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	task, err := repo.Create(ctx, domain.Task{WorkspaceID: ws.ID, StaffID: staffID, Title: "Clean fryer",
		Priority: "medium", Status: domain.TaskTodo, DueDate: &due, NeedsCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	handedIn := due.Add(16 * time.Hour)
	if err := repo.SetStatus(ctx, ws.ID, task.ID, domain.TaskDone, handedIn); err != nil {
		t.Fatal(err)
	}
	// The owner gets to it three days later.
	if err := repo.Check(ctx, ws.ID, task.ID, true, "", 0, handedIn.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, ws.ID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CompletedAt == nil || !got.CompletedAt.Equal(handedIn) {
		t.Errorf("completed at %v, want the hand-in time %v", got.CompletedAt, handedIn)
	}
	counts, err := NewPerformanceRepository(New(pool)).TaskCounts(ctx, ws.ID, DateRange{}, due.AddDate(0, 0, 5), "UTC", staffID)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[0].WithDue != 1 || counts[0].OnTime != 1 {
		t.Errorf("performance counts = %+v, want 1 of 1 on time", counts)
	}
}
