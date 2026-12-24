package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

func TestOverallRatingSkipsUnrated(t *testing.T) {
	if got := domain.OverallRating(5, 4, 5, 4, 0); got != 4.5 {
		t.Errorf("training not applicable: got %v, want 4.5", got)
	}
	if got := domain.OverallRating(3, 3, 4, 4, 4); got != 3.6 {
		t.Errorf("got %v, want 3.6", got)
	}
	if got := domain.OverallRating(0, 0); got != 0 {
		t.Errorf("nothing rated: got %v", got)
	}
}

func TestCancelledTasksAreNeverOverdue(t *testing.T) {
	today := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	due := today.AddDate(0, 0, -3)
	for status, want := range map[string]bool{
		domain.TaskTodo: true, domain.TaskInProgress: true, domain.TaskDone: false, domain.TaskCancelled: false,
	} {
		if got := (domain.Task{Status: status, DueDate: &due}).Overdue(today); got != want {
			t.Errorf("%s: overdue = %v", status, got)
		}
	}
}

func TestCompletionPercentWithNothingAssigned(t *testing.T) {
	if got := (domain.StaffTaskCounts{}).CompletionPercent(); got != -1 {
		t.Errorf("got %d, want -1 (not 0: nothing assigned is not a failure)", got)
	}
	if got := (domain.StaffTaskCounts{Assigned: 3, Completed: 2}).CompletionPercent(); got != 67 {
		t.Errorf("got %d, want 67", got)
	}
}

func TestRankPeople(t *testing.T) {
	sp := func(name string, rating float64, reviews, assigned, done int) StaffPerformance {
		return StaffPerformance{
			Name:    name,
			Ratings: domain.StaffRatingStats{Overall: rating, Reviews: reviews},
			Tasks:   domain.StaffTaskCounts{Assigned: assigned, Completed: done},
		}
	}
	people := []StaffPerformance{
		sp("Unrated", 0, 0, 10, 10),
		sp("Low", 2.5, 4, 4, 4),
		sp("TopB", 4.5, 2, 4, 2),
		sp("TopA", 4.5, 3, 4, 4),
		sp("TieA", 3.0, 1, 2, 1),
		sp("TieB", 3.0, 1, 2, 1),
	}
	rankPeople(people)
	wantOrder := []string{"TopA", "TopB", "TieA", "TieB", "Low", "Unrated"}
	wantRank := []int{1, 2, 3, 3, 5, 0}
	for i, p := range people {
		if p.Name != wantOrder[i] || p.Rank != wantRank[i] {
			t.Errorf("#%d: %s rank %d, want %s rank %d", i, p.Name, p.Rank, wantOrder[i], wantRank[i])
		}
	}
}

func TestResolvePeriod(t *testing.T) {
	s := &PerformanceService{loc: time.UTC, now: func() time.Time {
		return time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC) // a Wednesday
	}}
	check := func(key, from, to, wantFrom, wantTo string) {
		t.Helper()
		p, err := s.ResolvePeriod(context.Background(), key, from, to)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if wantFrom == "" {
			if p.From != nil || p.To != nil {
				t.Errorf("%s: want open range", key)
			}
			return
		}
		if p.From.Format("2006-01-02") != wantFrom || p.To.Format("2006-01-02") != wantTo {
			t.Errorf("%s: %s – %s", key, p.From.Format("2006-01-02"), p.To.Format("2006-01-02"))
		}
	}
	check("day", "", "", "2026-12-09", "2026-12-09")
	check("week", "", "", "2026-12-07", "2026-12-13")
	check("month", "", "", "2026-12-01", "2026-12-31")
	check("", "", "", "2026-12-01", "2026-12-31")
	check("all", "", "", "", "")
	check("custom", "2026-11-01", "2026-11-15", "2026-11-01", "2026-11-15")

	var fe FieldErrors
	if _, err := s.ResolvePeriod(context.Background(), "custom", "2026-11-15", "2026-11-01"); !errors.As(err, &fe) || fe["to"] == "" {
		t.Errorf("reversed range: %v", err)
	}
	if _, err := s.ResolvePeriod(context.Background(), "custom", "soon", ""); !errors.As(err, &fe) || fe["from"] == "" {
		t.Errorf("bad dates: %v", err)
	}

	p, _ := s.ResolvePeriod(context.Background(), "week", "", "")
	prev, ok := p.previous()
	if !ok || prev.From.Format("2006-01-02") != "2026-11-30" || prev.To.Format("2006-01-02") != "2026-12-06" {
		t.Errorf("previous week: %v %v", prev.From, prev.To)
	}
}

func TestAddResourceRejectsUnsafeLinks(t *testing.T) {
	s := &PerformanceService{}
	for _, link := range []string{"javascript:alert(1)", "ftp://example.com", "example.com", "https://"} {
		_, err := s.AddResource(context.Background(), 1, 1, domain.ResourceVideo, "Video", link, nil)
		var fe FieldErrors
		if !errors.As(err, &fe) || fe["resource_url"] == "" {
			t.Errorf("%q: %v", link, err)
		}
	}
}

// The day is the business's own, not the app's (#1516): 06:30 UTC is still
// the evening before in Los Angeles.
func TestPerformanceUsesBusinessTimeZone(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	s := &PerformanceService{loc: chicago, now: func() time.Time {
		return time.Date(2026, 12, 23, 6, 30, 0, 0, time.UTC)
	}}
	for zone, want := range map[string]string{"America/Los_Angeles": "2026-12-22", "": "2026-12-23"} {
		ctx := config.WithBusinessLocation(context.Background(), zone)
		if got := s.Today(ctx).Format(time.DateOnly); got != want {
			t.Errorf("zone %q: today is %s, want %s", zone, got, want)
		}
		p, err := s.ResolvePeriod(ctx, "day", "", "")
		if err != nil || p.From.Format(time.DateOnly) != want {
			t.Errorf("zone %q: the day filter starts %v (%v), want %s", zone, p.From, err, want)
		}
		if zone != "" && s.tz(ctx) != zone {
			t.Errorf("counts use %s, want %s", s.tz(ctx), zone)
		}
	}
}
