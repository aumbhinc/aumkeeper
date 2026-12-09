package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

type fakeReportRepo struct{ from, to, today, start, end time.Time }

func (f *fakeReportRepo) Executive(_ context.Context, _ int, from, to, today, start, end time.Time) (domain.ExecutiveSummary, error) {
	f.from, f.to, f.today, f.start, f.end = from, to, today, start, end
	return domain.ExecutiveSummary{From: from, To: to}, nil
}

func TestExecutiveRange(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	repo := &fakeReportRepo{}
	svc := NewReportService(repo, loc)
	svc.now = func() time.Time { return time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC) } // Dec 6 in Chicago

	from, to := svc.MonthToDate(context.Background())
	if !from.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !to.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("month to date: %v – %v", from, to)
	}
	if _, err := svc.Executive(context.Background(), 1, from, to); err != nil {
		t.Fatal(err)
	}
	if !repo.start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) || !repo.end.Equal(time.Date(2026, 12, 7, 0, 0, 0, 0, loc)) {
		t.Fatalf("hours window: %v – %v", repo.start, repo.end)
	}
	if !repo.today.Equal(to) {
		t.Fatalf("today: %v", repo.today)
	}

	for name, r := range map[string][2]time.Time{
		"backwards": {to, from},
		"too long":  {to.AddDate(0, 0, -MaxReportDays), to},
	} {
		if _, err := svc.Executive(context.Background(), 1, r[0], r[1]); !errors.Is(err, ErrReportRange) {
			t.Errorf("%s: want ErrReportRange, got %v", name, err)
		}
	}
	if _, err := svc.Executive(context.Background(), 1, to.AddDate(0, 0, 1-MaxReportDays), to); err != nil {
		t.Errorf("366 days should be allowed: %v", err)
	}
	if _, err := svc.Executive(context.Background(), 0, from, to); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("no workspace: %v", err)
	}
}

func TestExecutiveUsesWorkspaceDayForShiftWindow(t *testing.T) {
	repo := &fakeReportRepo{}
	svc := NewReportService(repo, time.UTC)
	for _, tc := range []struct {
		zone string
		want time.Duration
	}{
		{"America/Chicago", 25 * time.Hour},
		{"Asia/Tokyo", 24 * time.Hour},
	} {
		ctx := config.WithBusinessLocation(context.Background(), tc.zone)
		date := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		if _, err := svc.Executive(ctx, 1, date, date); err != nil {
			t.Fatal(err)
		}
		if !repo.from.Equal(date) || !repo.to.Equal(date) || repo.end.Sub(repo.start) != tc.want {
			t.Fatalf("%s: labels %s–%s, window %s–%s", tc.zone, repo.from, repo.to, repo.start, repo.end)
		}
	}
}
