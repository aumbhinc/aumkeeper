package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakePayrollRepo struct {
	staff   []domain.StaffPay
	created []domain.PayrollRun
	dupe    bool
	overlap bool
}

func (f *fakePayrollRepo) StaffPay(context.Context, int) ([]domain.StaffPay, error) {
	return f.staff, nil
}
func (f *fakePayrollRepo) HoursStamp(context.Context, int, time.Time, time.Time) (string, error) {
	return "", nil
}
func (f *fakePayrollRepo) Create(_ context.Context, run domain.PayrollRun, _ int) (domain.PayrollRun, error) {
	if f.dupe {
		return run, repository.ErrDuplicate
	}
	if f.overlap {
		return run, repository.ErrPayRunOverlap
	}
	run.ID = len(f.created) + 1
	f.created = append(f.created, run)
	return run, nil
}
func (f *fakePayrollRepo) List(context.Context, int, int) ([]domain.PayrollRun, error) {
	return f.created, nil
}
func (f *fakePayrollRepo) MarkPaid(context.Context, int, int, time.Time) error { return nil }
func (f *fakePayrollRepo) DeleteDraft(context.Context, int, int) error         { return nil }

// payrollFixture: Chicago time, today is Wed Dec 16 2026.
func payrollFixture(t *testing.T) (*PayrollService, *fakePayrollRepo, *fakeEntries, *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakePayrollRepo{staff: []domain.StaffPay{
		{ID: 1, Name: "Ann", Status: "active", Wage: 20, Frequency: "hourly"},
		{ID: 2, Name: "Bob", Status: "active", Wage: 700, Frequency: "weekly"},
		{ID: 3, Name: "Cara", Status: "active", Wage: 5200, Frequency: "monthly"},
		{ID: 4, Name: "Dan", Status: "active", Wage: 52000, Frequency: "salary"},
		{ID: 5, Name: "Eve", Status: "active", Wage: 0, Frequency: "hourly"},
		{ID: 6, Name: "Fay", Status: "inactive", Wage: 30, Frequency: "hourly"},
		{ID: 7, Name: "Gus", Status: "inactive", Wage: 10, Frequency: "hourly"},
		{ID: 8, Name: "Hal", Status: "active", Wage: 15, Frequency: "daily"},
	}}
	entries := newFakeEntries()
	shift := func(staff int, name string, in, out time.Time) {
		entries.all = append(entries.all, domain.TimeEntry{ID: len(entries.all) + 1, StaffID: staff, StaffName: name, ClockIn: in, ClockOut: &out})
	}
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc) }
	// Ann: Mon–Fri Dec 7–11, 9h a day = 45h, plus Sun 23:00 → Mon 01:00
	// (1h in week 1, 1h in week 2), plus 10h on Tue Dec 15.
	for d := 7; d <= 11; d++ {
		shift(1, "Ann", at(d, 8), at(d, 17))
	}
	shift(1, "Ann", at(13, 23), at(14, 1))
	shift(1, "Ann", at(15, 8), at(15, 18))
	// Gus (inactive) worked 2h.
	shift(7, "Gus", at(8, 9), at(8, 11))

	svc := NewPayrollService(repo, entries, loc)
	svc.now = func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, loc) }
	return svc, repo, entries, loc
}

func lineFor(t *testing.T, run domain.PayrollRun, name string) domain.PayrollLine {
	t.Helper()
	for _, l := range run.Lines {
		if l.Name == name {
			return l
		}
	}
	t.Fatalf("no line for %s in %+v", name, run.Lines)
	return domain.PayrollLine{}
}

func TestPayrollPreviewOneWeek(t *testing.T) {
	svc, _, _, _ := payrollFixture(t)
	if got := svc.LastFullWeek(context.Background()); !got.Equal(time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("last full week: %v", got)
	}
	p, err := svc.Preview(context.Background(), 1, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Ended || len(p.OpenShifts) != 0 || !p.Run.PeriodEnd.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("preview: %+v", p)
	}
	ann := lineFor(t, p.Run, "Ann") // 46h: 40 regular + 6 overtime
	if ann.RegularHours != 40 || ann.OvertimeHours != 6 || ann.Gross != 980 || ann.PayType != "hourly" || ann.Rate != 20 {
		t.Errorf("Ann: %+v", ann)
	}
	for name, gross := range map[string]float64{"Bob": 700, "Cara": 1200, "Dan": 1000, "Eve": 0, "Gus": 20, "Hal": 0} {
		if l := lineFor(t, p.Run, name); l.Gross != gross {
			t.Errorf("%s: gross %v, want %v (%+v)", name, l.Gross, gross, l)
		}
	}
	if l := lineFor(t, p.Run, "Eve"); l.Note != "No wage set" {
		t.Errorf("Eve note: %q", l.Note)
	}
	if l := lineFor(t, p.Run, "Hal"); l.Note == "" {
		t.Error("Hal: unknown frequency should be noted")
	}
	for _, l := range p.Run.Lines {
		if l.Name == "Fay" {
			t.Error("inactive staff with no hours should not be paid")
		}
	}
	if p.Run.TotalGross != 980+700+1200+1000+20 {
		t.Errorf("total: %v", p.Run.TotalGross)
	}
}

func TestPayrollPreviewTwoWeeks(t *testing.T) {
	svc, _, _, _ := payrollFixture(t)
	p, err := svc.Preview(context.Background(), 1, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), 2)
	if err != nil {
		t.Fatal(err)
	}
	// Week 2 is not over (today is Wed Dec 16).
	if p.Ended {
		t.Fatal("a period ending Dec 20 has not ended on Dec 16")
	}
	ann := lineFor(t, p.Run, "Ann") // week 1: 40 + 6 OT; week 2: 11h regular
	if ann.RegularHours != 51 || ann.OvertimeHours != 6 || ann.Gross != 51*20+6*30 {
		t.Errorf("Ann: %+v", ann)
	}
	if l := lineFor(t, p.Run, "Bob"); l.Gross != 1400 || l.Rate != 700 {
		t.Errorf("Bob: %+v", l)
	}
}

func TestPayrollSaveRules(t *testing.T) {
	ctx := context.Background()
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

	svc, repo, entries, loc := payrollFixture(t)
	for _, bad := range []struct {
		start time.Time
		weeks int
	}{{monday.AddDate(0, 0, 1), 1}, {monday, 0}, {monday, 3}} {
		if _, err := svc.Preview(ctx, 1, bad.start, bad.weeks); !errors.Is(err, ErrPayPeriod) {
			t.Errorf("%v/%d: want ErrPayPeriod, got %v", bad.start, bad.weeks, err)
		}
	}
	if _, err := svc.Save(ctx, 1, monday.AddDate(0, 0, 7), 1, 1); !errors.Is(err, ErrPayPeriodOpen) {
		t.Errorf("current week: want ErrPayPeriodOpen, got %v", err)
	}

	// An open shift in the period blocks saving.
	entries.all = append(entries.all, domain.TimeEntry{ID: 99, StaffID: 2, StaffName: "Bob", ClockIn: time.Date(2026, 12, 12, 9, 0, 0, 0, loc)})
	if _, err := svc.Save(ctx, 1, monday, 1, 1); !errors.Is(err, ErrOpenShifts) {
		t.Errorf("open shift: want ErrOpenShifts, got %v", err)
	}
	entries.all = entries.all[:len(entries.all)-1]

	run, err := svc.Save(ctx, 1, monday, 1, 1)
	if err != nil || run.ID != 1 || len(repo.created) != 1 || run.TotalGross != 3900 {
		t.Fatalf("save: %v %+v", err, run)
	}
	repo.dupe = true
	if _, err := svc.Save(ctx, 1, monday, 1, 1); !errors.Is(err, ErrPayRunExists) {
		t.Errorf("duplicate: want ErrPayRunExists, got %v", err)
	}
	repo.dupe, repo.overlap = false, true
	if _, err := svc.Save(ctx, 1, monday, 1, 1); !errors.Is(err, ErrPayRunOverlap) {
		t.Errorf("overlap: want ErrPayRunOverlap, got %v", err)
	}
}

// Someone with hours and no pay (#582): the run can be neither saved nor
// marked paid until the wage is set.
func TestPayrollRefusesUnpaidHours(t *testing.T) {
	ctx := context.Background()
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	svc, repo, entries, loc := payrollFixture(t)
	out := time.Date(2026, 12, 9, 17, 0, 0, 0, loc)
	entries.all = append(entries.all, domain.TimeEntry{ID: 50, StaffID: 5, StaffName: "Eve", ClockIn: time.Date(2026, 12, 9, 9, 0, 0, 0, loc), ClockOut: &out})

	if _, err := svc.Save(ctx, 1, monday, 1, 1); !errors.Is(err, ErrUnpaidHours) {
		t.Fatalf("no wage: want ErrUnpaidHours, got %v", err)
	}
	if len(repo.created) != 0 {
		t.Fatalf("a run was stored: %+v", repo.created)
	}

	// An unknown pay frequency is refused the same way.
	repo.staff[4].Wage = 20
	repo.staff[4].Frequency = "daily"
	if _, err := svc.Save(ctx, 1, monday, 1, 1); !errors.Is(err, ErrUnpaidHours) {
		t.Fatalf("unknown frequency: want ErrUnpaidHours, got %v", err)
	}

	// An older draft that already holds an unpaid line cannot be marked paid.
	repo.created = []domain.PayrollRun{{ID: 7, Status: domain.PayrollDraft, Lines: []domain.PayrollLine{{Name: "Eve", RegularHours: 8}}}}
	if err := svc.MarkPaid(ctx, 1, 7); !errors.Is(err, ErrUnpaidHours) {
		t.Fatalf("mark paid: want ErrUnpaidHours, got %v", err)
	}

	// Once the wage is set both go through.
	repo.staff[4].Frequency = "hourly"
	repo.created = nil
	if _, err := svc.Save(ctx, 1, monday, 1, 1); err != nil {
		t.Fatalf("with wage: %v", err)
	}
	if err := svc.MarkPaid(ctx, 1, 1); err != nil {
		t.Fatalf("mark paid with pay: %v", err)
	}
}
