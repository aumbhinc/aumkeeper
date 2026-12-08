package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Teammates rate each other: each person rates a task once (everyone's
// rating counts), teammate ratings are one a day, and the manager queue
// only clears when a manager has rated.
func TestPeerRatings(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "TRUNCATE task_reviews, tasks, staff, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "owner@example.com")
	accounts := NewAccountRepository(New(pool))
	ann, err := accounts.UpsertUser(ctx, "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	ben, err := accounts.UpsertUser(ctx, "ben@example.com")
	if err != nil {
		t.Fatal(err)
	}

	var annStaff, benStaff int
	for _, s := range []struct {
		id    *int
		first string
		email string
	}{{&annStaff, "Ann", "ann@example.com"}, {&benStaff, "Ben", "ben@example.com"}} {
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
			VALUES ($1, $2, 'Lee', 'Cashier', $3, 'active') RETURNING id`, ws.ID, s.first, s.email).Scan(s.id); err != nil {
			t.Fatal(err)
		}
	}
	tasks := NewTaskRepository(New(pool))
	task, err := tasks.Create(ctx, domain.Task{WorkspaceID: ws.ID, StaffID: annStaff, Title: "Restock", Priority: "medium", Status: domain.TaskTodo, Kind: domain.TaskKindWork})
	if err != nil {
		t.Fatal(err)
	}
	if err := tasks.SetStatus(ctx, ws.ID, task.ID, domain.TaskDone, time.Now()); err != nil {
		t.Fatal(err)
	}

	perf := NewPerformanceRepository(New(pool))
	rating := func(reviewer domain.User, stars int, manager bool) domain.TaskReview {
		return domain.TaskReview{WorkspaceID: ws.ID, TaskID: task.ID, StaffID: annStaff,
			Completion: stars, Quality: stars, Timeliness: stars, Consistency: stars, Overall: float64(stars),
			ReviewerID: reviewer.ID, ReviewerName: reviewer.Email, ByManager: manager}
	}

	// Ben (a teammate) rates Ann's task: it's still waiting for a manager.
	if _, err := perf.SaveReview(ctx, rating(ben, 4, false), "UTC"); err != nil {
		t.Fatal(err)
	}
	if n, _ := perf.AwaitingReview(ctx, ws.ID); n != 1 {
		t.Errorf("awaiting after a teammate rating = %d, want 1", n)
	}
	// Ben rates it again: his rating is replaced, not added.
	if _, err := perf.SaveReview(ctx, rating(ben, 2, false), "UTC"); err != nil {
		t.Fatal(err)
	}
	// The owner rates it too.
	owner, err := accounts.UpsertUser(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := perf.SaveReview(ctx, rating(owner, 5, true), "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if !saved.ByManager || saved.Kind != domain.ReviewKindTask || saved.StaffName != "Ann Lee" {
		t.Errorf("saved %+v", saved)
	}
	if n, _ := perf.AwaitingReview(ctx, ws.ID); n != 0 {
		t.Errorf("awaiting after the owner's rating = %d, want 0", n)
	}
	mine, err := perf.ReviewForTask(ctx, ws.ID, task.ID, ben.ID)
	if err != nil || mine.Overall != 2 || mine.ByManager {
		t.Errorf("Ben's rating %+v, %v", mine, err)
	}

	// Teammate ratings: one a day per rater, replaced on the same day.
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	tm := domain.TaskReview{WorkspaceID: ws.ID, StaffID: annStaff, Completion: 3, Quality: 3, Timeliness: 3, Consistency: 3,
		Overall: 3, ReviewerID: ben.ID, ReviewerName: "Ben"}
	if _, err := perf.SaveTeammateRating(ctx, tm, day); err != nil {
		t.Fatal(err)
	}
	tm.Completion, tm.Overall = 5, 3.5
	got, err := perf.SaveTeammateRating(ctx, tm, day)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != domain.ReviewKindTeammate || got.TaskID != 0 || got.Completion != 5 || got.RatedOn == nil {
		t.Errorf("teammate rating %+v", got)
	}
	if _, err := perf.SaveTeammateRating(ctx, tm, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := perf.TeammateRating(ctx, ws.ID, annStaff, ben.ID, day); err != nil {
		t.Errorf("teammate rating for the day: %v", err)
	}
	if _, err := perf.TeammateRating(ctx, ws.ID, annStaff, ann.ID, day); !errors.Is(err, ErrNotFound) {
		t.Errorf("Ann never rated herself: %v", err)
	}
	other := tm
	other.StaffID = 999999
	if _, err := perf.SaveTeammateRating(ctx, other, day); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown staff: %v", err)
	}

	// Ann's scorecard averages everyone: tasks 2 and 5, teammate 3.5 twice.
	stats, err := perf.RatingStats(ctx, ws.ID, DateRange{}, "UTC", annStaff)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || stats[0].Reviews != 4 || stats[0].Overall != 3.5 {
		t.Errorf("stats %+v", stats)
	}

	// Rateable: Ben already rated Ann's task; Ann can't rate her own; the
	// owner has a fresh task of Ben's to rate.
	benTask, err := tasks.Create(ctx, domain.Task{WorkspaceID: ws.ID, StaffID: benStaff, Title: "Mop", Priority: "low", Status: domain.TaskTodo, Kind: domain.TaskKindWork})
	if err != nil {
		t.Fatal(err)
	}
	if err := tasks.SetStatus(ctx, ws.ID, benTask.ID, domain.TaskDone, time.Now()); err != nil {
		t.Fatal(err)
	}
	since := time.Now().AddDate(0, 0, -14)
	if list, _ := perf.RateableTasks(ctx, ws.ID, ben.ID, []int{benStaff}, since, 30); len(list) != 0 {
		t.Errorf("Ben can rate %d tasks, want 0", len(list))
	}
	if list, _ := perf.RateableTasks(ctx, ws.ID, ann.ID, []int{annStaff}, since, 30); len(list) != 1 || list[0].ID != benTask.ID {
		t.Errorf("Ann can rate %+v, want Ben's task", list)
	}
	if list, _ := perf.RateableTasks(ctx, ws.ID, owner.ID, nil, since, 30); len(list) != 1 || list[0].ID != benTask.ID {
		t.Errorf("owner can rate %+v, want Ben's task", list)
	}
}
