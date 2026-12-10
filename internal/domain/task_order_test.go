package domain

import (
	"testing"
	"time"
)

func TestSortByUrgency(t *testing.T) {
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	day := func(n int) *time.Time { d := today.AddDate(0, 0, n); return &d }
	at := func(n int) time.Time { return today.Add(time.Duration(n) * time.Hour) }
	tasks := []Task{
		{Title: "done yesterday", Status: TaskDone, DueDate: day(-3)},
		{Title: "low, no date", Status: TaskTodo, Priority: "low", CreatedAt: at(1)},
		{Title: "waiting for check", Status: TaskSubmitted, Priority: "critical"},
		{Title: "high, next week", Status: TaskTodo, Priority: "high", DueDate: day(7)},
		{Title: "critical, no date", Status: TaskTodo, Priority: "critical"},
		{Title: "medium, due tomorrow", Status: TaskTodo, Priority: "medium", DueDate: day(1)},
		{Title: "low, due today", Status: TaskTodo, Priority: "low", DueDate: day(0)},
		{Title: "overdue", Status: TaskTodo, Priority: "low", DueDate: day(-2)},
		{Title: "sent back", Status: TaskInProgress, CheckNote: "Wipe the steam wand too", DueDate: day(5)},
		{Title: "started, no date", Status: TaskInProgress, Priority: "medium"},
		{Title: "cancelled", Status: TaskCancelled},
		{Title: "medium, no date", Status: TaskTodo, Priority: "medium", CreatedAt: at(2)},
	}
	SortByUrgency(tasks, today)
	want := []string{
		"sent back", "overdue", "low, due today",
		"medium, due tomorrow", "critical, no date", "started, no date",
		"high, next week", "medium, no date", "low, no date",
		"waiting for check", "done yesterday", "cancelled",
	}
	for i, w := range want {
		if tasks[i].Title != w {
			got := make([]string, len(tasks))
			for j, t := range tasks {
				got[j] = t.Title
			}
			t.Fatalf("position %d = %q, want %q\ngot %q", i, tasks[i].Title, w, got)
		}
	}
}

// A critical task with no due date no longer sinks below every dated task.
func TestCriticalWithoutDateBeatsNormalWithDate(t *testing.T) {
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	next := today.AddDate(0, 0, 4)
	tasks := []Task{
		{Title: "normal in 4 days", Status: TaskTodo, Priority: "medium", DueDate: &next},
		{Title: "critical", Status: TaskTodo, Priority: "critical"},
	}
	SortByUrgency(tasks, today)
	if tasks[0].Title != "critical" {
		t.Fatalf("first = %q", tasks[0].Title)
	}
}

// Finished tasks keep the order they came in (newest completed first).
func TestClosedKeepOrder(t *testing.T) {
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	tasks := []Task{{Title: "b", Status: TaskDone}, {Title: "a", Status: TaskCancelled}, {Title: "c", Status: TaskDone}}
	SortByUrgency(tasks, today)
	if tasks[0].Title != "b" || tasks[1].Title != "a" || tasks[2].Title != "c" {
		t.Fatalf("closed tasks reordered: %v", tasks)
	}
}
