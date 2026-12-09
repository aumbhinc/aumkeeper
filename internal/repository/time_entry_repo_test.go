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
	if _, err := pool.Exec(ctx, "TRUNCATE staff, time_entries, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "tc@example.com").ID
	otherWS := newWorkspace(t, ctx, pool, "other@example.com").ID

	staff, err := NewStaffRepository(New(pool)).Create(ctx, domain.Staff{
		WorkspaceID: ws, EmployeeCode: "EMP-TC", FirstName: "Jane", MiddleName: "Q", LastName: "Doe",
		Role: "Cashier", Email: "tc@example.com", PhoneNumber: "555",
		TaxFileStatus: "not_filed", PaymentFrequency: "monthly", Status: "active",
	})
	if err != nil {
		t.Fatal(err)
	}

	repo := NewTimeEntryRepository(New(pool))
	in := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

	if _, err := repo.ClockOut(ctx, ws, staff.ID, in); !errors.Is(err, ErrNotClockedIn) {
		t.Fatalf("clock out with no shift: want ErrNotClockedIn, got %v", err)
	}
	if _, err := repo.ClockIn(ctx, ws, 999999, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown staff: want ErrNotFound, got %v", err)
	}

	// Another workspace cannot clock this staff member in or out.
	if _, err := repo.ClockIn(ctx, otherWS, staff.ID, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace clock in: want ErrNotFound, got %v", err)
	}

	e, err := repo.ClockIn(ctx, ws, staff.ID, in)
	if err != nil {
		t.Fatalf("clock in: %v", err)
	}
	if e.ID == 0 || !e.ClockIn.Equal(in) {
		t.Fatalf("unexpected entry: %+v", e)
	}
	if _, err := repo.ClockIn(ctx, ws, staff.ID, in.Add(time.Minute)); !errors.Is(err, ErrAlreadyClockedIn) {
		t.Fatalf("second clock in: want ErrAlreadyClockedIn, got %v", err)
	}

	open, err := repo.OpenShifts(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := open[staff.ID]; !ok || got.ID != e.ID {
		t.Fatalf("open shifts: %+v", open)
	}

	if _, err := repo.ClockOut(ctx, otherWS, staff.ID, in); !errors.Is(err, ErrNotClockedIn) {
		t.Fatalf("other workspace clock out: want ErrNotClockedIn, got %v", err)
	}
	if other, _ := repo.OpenShifts(ctx, otherWS); len(other) != 0 {
		t.Fatalf("other workspace sees open shifts: %+v", other)
	}
	if other, _ := repo.Recent(ctx, otherWS, 10); len(other) != 0 {
		t.Fatalf("other workspace sees shifts: %+v", other)
	}

	if foreign, err := repo.Overlapping(ctx, otherWS, in.Add(-time.Hour), in.Add(time.Hour)); err != nil || len(foreign) != 0 {
		t.Fatalf("foreign attendance report: %v, count %d", err, len(foreign))
	}
	if own, err := repo.OpenShifts(ctx, ws); err != nil || own[staff.ID].ID != e.ID {
		t.Fatal("foreign clock-out changed owner shift")
	}

	// Task and review boundaries use the same two isolated workspaces.
	tasks := NewTaskRepository(New(pool))
	task := domain.Task{WorkspaceID: ws, StaffID: staff.ID, Title: "Test assignment", Priority: "medium", Status: "submitted", NeedsCheck: true}
	foreignTask := task
	foreignTask.WorkspaceID = otherWS
	if _, err := tasks.Create(ctx, foreignTask); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign assignment: %v", err)
	}
	saved, err := tasks.Create(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Get(ctx, otherWS, saved.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign task detail: %v", err)
	}
	if err := tasks.Check(ctx, otherWS, saved.ID, true, "", 0, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign task approval: %v", err)
	}
	if err := tasks.Delete(ctx, otherWS, saved.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign task deletion: %v", err)
	}
	if own, err := tasks.Get(ctx, ws, saved.ID); err != nil || own.Status != "submitted" {
		t.Fatal("foreign mutation changed task")
	}
	if foreign, err := tasks.List(ctx, otherWS, TaskFilter{}); err != nil || len(foreign) != 0 {
		t.Fatal("foreign task list not isolated")
	}
	performance := NewPerformanceRepository(New(pool))
	if _, err := performance.SaveReview(ctx, domain.TaskReview{WorkspaceID: otherWS, TaskID: saved.ID}, "UTC"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign review: %v", err)
	}
	if foreign, err := performance.Reviews(ctx, otherWS, staff.ID, 10); err != nil || len(foreign) != 0 {
		t.Fatal("foreign review list not isolated")
	}

	out := in.Add(8 * time.Hour)
	closed, err := repo.ClockOut(ctx, ws, staff.ID, out)
	if err != nil {
		t.Fatalf("clock out: %v", err)
	}
	if closed.ClockOut == nil || !closed.ClockOut.Equal(out) {
		t.Fatalf("clock out time: %+v", closed)
	}

	// A clock-out earlier than clock-in (clock skew) is clamped, not rejected.
	if _, err := repo.ClockIn(ctx, ws, staff.ID, out.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	skew, err := repo.ClockOut(ctx, ws, staff.ID, out)
	if err != nil {
		t.Fatalf("skewed clock out: %v", err)
	}
	if skew.ClockOut.Before(skew.ClockIn) {
		t.Fatalf("clock out before clock in: %+v", skew)
	}

	recent, err := repo.Recent(ctx, ws, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 || recent[0].StaffName != "Jane Q Doe" || recent[1].ID != e.ID {
		t.Fatalf("recent: %+v", recent)
	}
	if open, _ := repo.OpenShifts(ctx, ws); len(open) != 0 {
		t.Fatalf("no shifts should be open: %+v", open)
	}

	// Overlapping: the 09:00–17:00 shift overlaps a window ending at 10:00
	// and one starting at 16:00, but not one starting exactly at 17:00.
	got, err := repo.Overlapping(ctx, ws, in.Add(-time.Hour), in.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != e.ID || got[0].StaffName != "Jane Q Doe" {
		t.Fatalf("overlapping morning: %+v", got)
	}
	if got, _ := repo.Overlapping(ctx, ws, out, out.Add(30*time.Minute)); len(got) != 0 {
		t.Fatalf("window starting at clock-out must not match: %+v", got)
	}
	if _, err := repo.ClockIn(ctx, ws, staff.ID, out.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.Overlapping(ctx, ws, out.Add(72*time.Hour), out.Add(73*time.Hour))
	if len(got) != 1 || got[0].ClockOut != nil {
		t.Fatalf("open shift should overlap later windows: %+v", got)
	}
}
