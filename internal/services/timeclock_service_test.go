package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// fakeEntries is an in-memory TimeEntryRepository.
type fakeEntries struct {
	open map[int]domain.TimeEntry
	all  []domain.TimeEntry
	err  error
}

func newFakeEntries() *fakeEntries { return &fakeEntries{open: map[int]domain.TimeEntry{}} }

func (f *fakeEntries) ClockIn(_ context.Context, _ int, staffID int, at time.Time) (domain.TimeEntry, error) {
	if f.err != nil {
		return domain.TimeEntry{}, f.err
	}
	if _, ok := f.open[staffID]; ok {
		return domain.TimeEntry{}, repository.ErrAlreadyClockedIn
	}
	e := domain.TimeEntry{ID: len(f.all) + 1, StaffID: staffID, ClockIn: at}
	f.open[staffID] = e
	f.all = append(f.all, e)
	return e, nil
}

func (f *fakeEntries) ClockOut(_ context.Context, _ int, staffID int, at time.Time) (domain.TimeEntry, error) {
	e, ok := f.open[staffID]
	if !ok {
		return domain.TimeEntry{}, repository.ErrNotClockedIn
	}
	delete(f.open, staffID)
	e.ClockOut = &at
	f.all[e.ID-1] = e
	return e, nil
}

func (f *fakeEntries) OpenShifts(context.Context, int) (map[int]domain.TimeEntry, error) {
	return f.open, nil
}

func (f *fakeEntries) Recent(_ context.Context, _ int, limit int) ([]domain.TimeEntry, error) {
	var out []domain.TimeEntry
	for i := len(f.all) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, f.all[i])
	}
	return out, nil
}

func (f *fakeEntries) Overlapping(_ context.Context, _ int, from, to time.Time) ([]domain.TimeEntry, error) {
	var out []domain.TimeEntry
	for _, e := range f.all {
		if e.ClockIn.Before(to) && (e.ClockOut == nil || e.ClockOut.After(from)) {
			out = append(out, e)
		}
	}
	return out, nil
}

func TestClockInOut(t *testing.T) {
	entries := newFakeEntries()
	svc := NewTimeClockService(&fakeRepo{}, entries)
	start := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return start }
	ctx := context.Background()

	if _, err := svc.ClockOut(ctx, 1, 1); !errors.Is(err, ErrNotClockedIn) {
		t.Fatalf("clock out before in: want ErrNotClockedIn, got %v", err)
	}
	if _, err := svc.ClockIn(ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ClockIn(ctx, 1, 1); !errors.Is(err, ErrAlreadyClockedIn) {
		t.Fatalf("double clock in: want ErrAlreadyClockedIn, got %v", err)
	}

	svc.now = func() time.Time { return start.Add(8*time.Hour + 30*time.Minute) }
	e, err := svc.ClockOut(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Duration(time.Time{}); got != 8*time.Hour+30*time.Minute {
		t.Fatalf("duration: got %s", got)
	}
}

func TestClockRejectsBadStaffID(t *testing.T) {
	svc := NewTimeClockService(&fakeRepo{}, newFakeEntries())
	if _, err := svc.ClockIn(context.Background(), 1, 0); !errors.Is(err, ErrUnknownStaff) {
		t.Fatalf("want ErrUnknownStaff, got %v", err)
	}
	svc = NewTimeClockService(&fakeRepo{}, &fakeEntries{err: repository.ErrNotFound})
	if _, err := svc.ClockIn(context.Background(), 1, 99); !errors.Is(err, ErrUnknownStaff) {
		t.Fatalf("missing staff: want ErrUnknownStaff, got %v", err)
	}
}

func TestBoard(t *testing.T) {
	staff := &fakeRepo{created: []domain.Staff{
		{ID: 1, FirstName: "Jane", LastName: "Doe", Role: "Cashier", Status: "active"},
		{ID: 2, FirstName: "Old", LastName: "Timer", Role: "Cook", Status: "inactive"},
		{ID: 3, FirstName: "Still", LastName: "Here", Role: "Cook", Status: "inactive"},
	}}
	entries := newFakeEntries()
	svc := NewTimeClockService(staff, entries)
	ctx := context.Background()
	if _, err := svc.ClockIn(ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ClockIn(ctx, 1, 3); err != nil {
		t.Fatal(err)
	}

	b, err := svc.Board(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Staff) != 2 {
		t.Fatalf("want active staff plus inactive-on-clock (2), got %+v", b.Staff)
	}
	if b.Staff[0].Name != "Jane Doe" || b.Staff[0].OpenShift == nil {
		t.Fatalf("Jane should be on the clock: %+v", b.Staff[0])
	}
	if b.Staff[1].StaffID != 3 || b.Staff[1].OpenShift == nil {
		t.Fatalf("inactive staff with open shift must stay visible: %+v", b.Staff[1])
	}
	if len(b.Recent) != 2 {
		t.Fatalf("want 2 recent shifts, got %d", len(b.Recent))
	}
}
