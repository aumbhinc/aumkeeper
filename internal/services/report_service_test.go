package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

type fakeReportRepo struct{ from, to, today, start, end time.Time }

func (*fakeReportRepo) TaxOnBooks(context.Context, int, time.Time, time.Time) (accounting.TaxOnBooks, error) {
	return accounting.TaxOnBooks{}, nil
}

func (f *fakeReportRepo) Executive(_ context.Context, _ int, from, to, today, start, end time.Time) (domain.ExecutiveSummary, error) {
	f.from, f.to, f.today, f.start, f.end = from, to, today, start, end
	return domain.ExecutiveSummary{From: from, To: to}, nil
}

func (f *fakeReportRepo) Waste(_ context.Context, _ int, start, end time.Time) (domain.WasteReport, error) {
	f.start, f.end = start, end
	return domain.WasteReport{}, nil
}

func (f *fakeReportRepo) ProductReport(_ context.Context, _ int, from, to time.Time, _ string) (domain.ProductReport, error) {
	f.from, f.to = from, to
	return domain.ProductReport{}, nil
}

// The waste report (#1117) covers the business's own days, like staff hours.
func TestWasteUsesBusinessDays(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	repo := &fakeReportRepo{}
	svc := NewReportService(repo, loc)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	if _, err := svc.Waste(context.Background(), 1, from, to); err != nil {
		t.Fatal(err)
	}
	if !repo.start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, loc)) || !repo.end.Equal(time.Date(2026, 12, 7, 0, 0, 0, 0, loc)) {
		t.Fatalf("waste window: %v – %v", repo.start, repo.end)
	}
	if _, err := svc.Waste(context.Background(), 1, to, from); !errors.Is(err, ErrReportRange) {
		t.Errorf("backwards: want ErrReportRange, got %v", err)
	}
	if _, err := svc.Waste(context.Background(), 0, from, to); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("no workspace: %v", err)
	}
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
		zone                   string
		springUTC, autumnUTC   int
		springHours, fallHours int
	}{
		{"America/New_York", 5, 4, 23, 25},
		{"America/Chicago", 6, 5, 23, 25},
		{"America/Denver", 7, 6, 23, 25},
		{"America/Los_Angeles", 8, 7, 23, 25},
		{"America/Anchorage", 9, 8, 23, 25},
		{"Pacific/Honolulu", 10, 10, 24, 24},
		{"Asia/Tokyo", -9, -9, 24, 24},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			ctx := config.WithBusinessLocation(context.Background(), tc.zone)
			for _, day := range []struct {
				date  time.Time
				hour  int
				hours int
			}{
				{time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC), tc.springUTC, tc.springHours},
				{time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), tc.autumnUTC, tc.fallHours},
			} {
				if _, err := svc.Executive(ctx, 1, day.date, day.date); err != nil {
					t.Fatal(err)
				}
				start := day.date.Add(time.Duration(day.hour) * time.Hour)
				if !repo.from.Equal(day.date) || !repo.to.Equal(day.date) || !repo.start.Equal(start) ||
					!repo.end.Equal(start.Add(time.Duration(day.hours)*time.Hour)) {
					t.Errorf("%s: report labels %s–%s, window %s–%s; want %s–%s", day.date.Format(time.DateOnly),
						repo.from, repo.to, repo.start, repo.end, start, start.Add(time.Duration(day.hours)*time.Hour))
				}
			}
		})
	}
}
