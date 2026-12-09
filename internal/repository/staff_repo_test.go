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
		Email: "jane@example.com", PhoneNumber: "555",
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
	if none, _ := NewStaffRepository(New(pool)).List(ctx, 999999); len(none) != 0 {
		t.Fatalf("unknown workspace should list nothing: %+v", none)
	}
}

// Get, Update and Delete stay inside the workspace; Delete keeps staff
// with time clock history.
func TestStaffRepositoryEditDelete(t *testing.T) {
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

	jane, err := repo.Create(ctx, domain.Staff{
		WorkspaceID: ws.ID, EmployeeCode: "EMP-1", FirstName: "Jane", LastName: "Doe",
		Role: "Cashier", Email: "jane@example.com", PhoneNumber: "555-123-4567",
		TaxFileStatus: "not_filed",
		Wage:          18.5, Status: "active", State: "Texas", ZipCode: "78701",
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := repo.Get(ctx, ws.ID, jane.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Wage != 18.5 || got.State != "Texas" {
		t.Fatalf("Get: %+v", got)
	}
	if _, err := repo.Get(ctx, other.ID, jane.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get from another workspace: %v", err)
	}

	got.Role = "Manager"
	got.Wage = 22
	got.Status = "inactive"
	updated, err := repo.Update(ctx, got)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Role != "Manager" || updated.Wage != 22 || updated.Status != "inactive" {
		t.Fatalf("update: %+v", updated)
	}
	// Another workspace cannot update it.
	got.WorkspaceID = other.ID
	if _, err := repo.Update(ctx, got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace update: %v", err)
	}

	// Delete: not from another workspace; not with time clock history.
	if err := repo.Delete(ctx, other.ID, jane.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace delete: %v", err)
	}
	// A foreign mutation must leave compensation intact.
	ownerStaff, err := repo.Get(ctx, ws.ID, jane.ID)
	if err != nil || ownerStaff.Wage != 22 {
		t.Fatal("foreign mutation changed owner staff or exposed sensitive data")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, NOW())", jane.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, ws.ID, jane.ID); !errors.Is(err, ErrHasTimeEntries) {
		t.Fatalf("delete with history: %v", err)
	}
	pool.Exec(ctx, "DELETE FROM time_entries")
	if err := repo.Delete(ctx, ws.ID, jane.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, ws.ID, jane.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("still there after delete: %v", err)
	}

}
