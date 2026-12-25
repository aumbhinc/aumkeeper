package services

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type spawnRepo struct {
	repository.TaskRepository
	task domain.Task
	due  time.Time
}

func (r *spawnRepo) Get(context.Context, int, int) (domain.Task, error) { return r.task, nil }
func (r *spawnRepo) SpawnNext(_ context.Context, _, _ int, due time.Time, _ int) (int, error) {
	r.due = due
	return 2, nil
}

// The next due date is counted from the business's today. At 8pm in Chicago
// the server's UTC date is already tomorrow, which skipped a day.
func TestRepeatingTaskUsesTheBusinessDay(t *testing.T) {
	ctx := config.WithBusinessLocation(context.Background(), "America/Chicago")
	repo := &spawnRepo{task: domain.Task{ID: 1, Status: domain.TaskDone, Repeat: domain.TaskRepeatDaily}}
	s := NewTaskService(repo)
	// Wednesday 23 December, 8pm in Chicago.
	s.now = func() time.Time { return time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC) }
	s.spawnRepeat(ctx, 1, 1)
	if got, want := repo.due.Format(time.DateOnly), "2026-12-24"; got != want {
		t.Errorf("next due %s, want %s", got, want)
	}
}
