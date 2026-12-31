package repository

import (
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// A repeating task must not keep coming back to someone who is no longer
// active: the next occurrence is left unassigned for the owner to give out.
func TestRepeatingTaskLeavesAnInactivePerson(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	ws := newWorkspace(t, ctx, pool, "owner@example.com")
	repo := NewTaskRepository(New(pool))
	due := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		status string
		keeps  bool
	}{{"active", true}, {"inactive", false}} {
		var staffID int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, employee_code, first_name, last_name, job_role, email, status)
			VALUES ($1,$2,'Ann','Lee','cook',$2 || '@example.com',$2) RETURNING id`, ws.ID, tc.status).Scan(&staffID); err != nil {
			t.Fatal(err)
		}
		task, err := repo.Create(ctx, domain.Task{WorkspaceID: ws.ID, StaffID: staffID, Title: "Mop",
			Priority: "medium", Status: domain.TaskTodo, DueDate: &due, Repeat: domain.TaskRepeatDaily})
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.SetStatus(ctx, ws.ID, task.ID, domain.TaskDone, due); err != nil {
			t.Fatal(err)
		}
		id, err := repo.SpawnNext(ctx, ws.ID, task.ID, due.AddDate(0, 0, 1), 0)
		if err != nil || id == 0 {
			t.Fatalf("%s: spawn = %d, %v", tc.status, id, err)
		}
		next, err := repo.Get(ctx, ws.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if tc.keeps {
			want = staffID
		}
		if next.StaffID != want {
			t.Errorf("%s: next occurrence assigned to %d, want %d", tc.status, next.StaffID, want)
		}
	}
}
