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
func TestPayrollRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE payroll_lines, payroll_runs, ledger_entries, staff, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")

	var annID int
	if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, wage, payment_frequency, status)
		VALUES ($1, 'Ann', 'Lee', 'Cashier', 'ann@x.co', 18.50, 'hourly', 'active') RETURNING id`, ws.ID).Scan(&annID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
		VALUES ($1, 'Zed', 'X', 'Cook', 'z@x.co', 'active')`, other.ID); err != nil {
		t.Fatal(err)
	}

	repo := NewPayrollRepository(New(pool))
	staff, err := repo.StaffPay(ctx, ws.ID)
	if err != nil || len(staff) != 1 || staff[0] != (domain.StaffPay{ID: annID, Name: "Ann Lee", Status: "active", Wage: 18.5, Frequency: "hourly"}) {
		t.Fatalf("staff pay: %v %+v", err, staff)
	}

	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	run := domain.PayrollRun{WorkspaceID: ws.ID, PeriodStart: d(7), PeriodEnd: d(13), TotalGross: 795.5, Lines: []domain.PayrollLine{
		{StaffID: annID, Name: "Ann Lee", PayType: "hourly", Rate: 18.5, RegularHours: 40, OvertimeHours: 2, Gross: 795.5},
	}}
	saved, err := repo.Create(ctx, run, 0)
	if err != nil || saved.ID == 0 || saved.Status != "draft" {
		t.Fatalf("create: %v %+v", err, saved)
	}
	if _, err := repo.Create(ctx, run, 0); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("same period twice: %v", err)
	}

	list, err := repo.List(ctx, ws.ID, 10)
	if err != nil || len(list) != 1 || len(list[0].Lines) != 1 || list[0].Lines[0] != run.Lines[0] || list[0].Weeks() != 1 {
		t.Fatalf("list: %v %+v", err, list)
	}
	if l, _ := repo.List(ctx, other.ID, 10); len(l) != 0 {
		t.Fatal("other workspace must not see the run")
	}

	if err := repo.MarkPaid(ctx, other.ID, saved.ID, d(14)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace mark paid: %v", err)
	}
	if err := repo.DeleteDraft(ctx, other.ID, saved.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign draft deletion: %v", err)
	}
	if foreign, err := repo.StaffPay(ctx, other.ID); err != nil || len(foreign) != 1 || foreign[0].ID == annID {
		t.Fatal("foreign payroll staff list is not isolated")
	}
	if own, err := repo.List(ctx, ws.ID, 10); err != nil || len(own) != 1 || own[0].Status != "draft" || own[0].TotalGross != 795.5 {
		t.Fatal("foreign mutation changed owner payroll")
	}
	if err := repo.MarkPaid(ctx, ws.ID, saved.ID, d(14)); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkPaid(ctx, ws.ID, saved.ID, d(14)); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("mark paid twice: %v", err)
	}
	if err := repo.DeleteDraft(ctx, ws.ID, saved.ID); !errors.Is(err, ErrStatusChange) {
		t.Fatalf("delete paid run: %v", err)
	}

	// The paid run is a Payroll expense in the ledger.
	entries, err := NewLedgerRepository(New(pool)).List(ctx, ws.ID, d(1), d(31))
	if err != nil || len(entries) != 1 {
		t.Fatalf("ledger: %v %+v", err, entries)
	}
	e := entries[0]
	if !e.FromPayroll() || e.Kind != "expense" || e.Category != "Payroll" || e.Amount != 795.5 || !e.Date.Equal(d(14)) ||
		e.Description != "Pay run Dec 7 – Dec 13, 2026" {
		t.Fatalf("ledger entry: %+v", e)
	}

	// Deleting staff keeps the run's lines.
	if _, err := pool.Exec(ctx, "DELETE FROM staff WHERE id = $1", annID); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.List(ctx, ws.ID, 10); len(list[0].Lines) != 1 || list[0].Lines[0].StaffID != 0 || list[0].Lines[0].Name != "Ann Lee" {
		t.Fatalf("after deleting staff: %+v", list[0].Lines)
	}

	// Drafts can be deleted.
	run.PeriodStart, run.PeriodEnd = d(14), d(20)
	run.Lines[0].StaffID = 0 // Ann was deleted above
	draft, err := repo.Create(ctx, run, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteDraft(ctx, ws.ID, draft.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := repo.List(ctx, ws.ID, 10); len(list) != 1 {
		t.Fatalf("after delete: %d runs", len(list))
	}
}
