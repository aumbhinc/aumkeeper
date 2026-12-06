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

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestTimeEntryRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE staff, time_entries RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	staff, err := NewStaffRepository(New(pool)).Create(ctx, domain.Staff{
		EmployeeCode: "EMP-TC", FirstName: "Jane", MiddleName: "Q", LastName: "Doe",
		Role: "Cashier", Email: "tc@example.com", PhoneNumber: "555",
		TaxFileStatus: "not_filed", PaymentFrequency: "monthly", Status: "active",
	})
	if err != nil {
		t.Fatal(err)
	}

	repo := NewTimeEntryRepository(New(pool))
	in := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

	if _, err := repo.ClockOut(ctx, staff.ID, in); !errors.Is(err, ErrNotClockedIn) {
		t.Fatalf("clock out with no shift: want ErrNotClockedIn, got %v", err)
	}
	if _, err := repo.ClockIn(ctx, 999999, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown staff: want ErrNotFound, got %v", err)
	}

	e, err := repo.ClockIn(ctx, staff.ID, in)
	if err != nil {
		t.Fatalf("clock in: %v", err)
	}
	if e.ID == 0 || !e.ClockIn.Equal(in) {
		t.Fatalf("unexpected entry: %+v", e)
	}
	if _, err := repo.ClockIn(ctx, staff.ID, in.Add(time.Minute)); !errors.Is(err, ErrAlreadyClockedIn) {
		t.Fatalf("second clock in: want ErrAlreadyClockedIn, got %v", err)
	}

	open, err := repo.OpenShifts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := open[staff.ID]; !ok || got.ID != e.ID {
		t.Fatalf("open shifts: %+v", open)
	}

	out := in.Add(8 * time.Hour)
	closed, err := repo.ClockOut(ctx, staff.ID, out)
	if err != nil {
		t.Fatalf("clock out: %v", err)
	}
	if closed.ClockOut == nil || !closed.ClockOut.Equal(out) {
		t.Fatalf("clock out time: %+v", closed)
	}

	// A clock-out earlier than clock-in (clock skew) is clamped, not rejected.
	if _, err := repo.ClockIn(ctx, staff.ID, out.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	skew, err := repo.ClockOut(ctx, staff.ID, out)
	if err != nil {
		t.Fatalf("skewed clock out: %v", err)
	}
	if skew.ClockOut.Before(skew.ClockIn) {
		t.Fatalf("clock out before clock in: %+v", skew)
	}

	recent, err := repo.Recent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 || recent[0].StaffName != "Jane Q Doe" || recent[1].ID != e.ID {
		t.Fatalf("recent: %+v", recent)
	}
	if open, _ := repo.OpenShifts(ctx); len(open) != 0 {
		t.Fatalf("no shifts should be open: %+v", open)
	}

	// Overlapping: the 09:00–17:00 shift overlaps a window ending at 10:00
	// and one starting at 16:00, but not one starting exactly at 17:00.
	got, err := repo.Overlapping(ctx, in.Add(-time.Hour), in.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != e.ID || got[0].StaffName != "Jane Q Doe" {
		t.Fatalf("overlapping morning: %+v", got)
	}
	if got, _ := repo.Overlapping(ctx, out, out.Add(30*time.Minute)); len(got) != 0 {
		t.Fatalf("window starting at clock-out must not match: %+v", got)
	}
	if _, err := repo.ClockIn(ctx, staff.ID, out.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.Overlapping(ctx, out.Add(72*time.Hour), out.Add(73*time.Hour))
	if len(got) != 1 || got[0].ClockOut != nil {
		t.Fatalf("open shift should overlap later windows: %+v", got)
	}
}
