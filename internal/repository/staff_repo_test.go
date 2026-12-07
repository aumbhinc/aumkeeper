package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration test: runs only when TEST_DATABASE_URL points at a disposable
// database with migrations applied. Never point it at production.
func TestStaffRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE staff, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")

	repo := NewStaffRepository(New(pool))
	s := domain.Staff{
		WorkspaceID:  ws.ID,
		EmployeeCode: "EMP-1", FirstName: "Jane", LastName: "Doe", Role: "Cashier",
		Email: "jane@example.com", PhoneNumber: "555", SSN: "123-45-6789",
		TaxFileStatus: "not_filed", DependentClaims: 2, Wage: 18.5,
		PaymentFrequency: "monthly", Comments: "note", Status: "active",
	}
	created, err := repo.Create(ctx, s)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID == 0 || created.CreatedAt.IsZero() {
		t.Fatalf("id/timestamps not returned: %+v", created)
	}

	s.EmployeeCode = "EMP-2"
	if _, err := repo.Create(ctx, s); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate email: want ErrDuplicate, got %v", err)
	}

	// The same email and code may exist in another workspace.
	s.EmployeeCode = "EMP-1"
	s.WorkspaceID = other.ID
	if _, err := repo.Create(ctx, s); err != nil {
		t.Fatalf("same email in another workspace: %v", err)
	}

	list, err := repo.List(ctx, ws.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].Email != "jane@example.com" || list[0].Role != "Cashier" || list[0].WorkspaceID != ws.ID {
		t.Fatalf("unexpected list: %+v", list)
	}
	rates, err := repo.PayRates(ctx, ws.ID)
	if err != nil {
		t.Fatalf("pay rates: %v", err)
	}
	if r := rates[created.ID]; len(rates) != 1 || r.Wage != 18.5 || r.Frequency != "monthly" || r.Status != "active" {
		t.Fatalf("unexpected pay rates: %+v", rates)
	}
	if none, _ := NewStaffRepository(New(pool)).List(ctx, 999999); len(none) != 0 {
		t.Fatalf("unknown workspace should list nothing: %+v", none)
	}
	if list[0].SSN != "" {
		t.Fatal("List must not return SSN")
	}
}
