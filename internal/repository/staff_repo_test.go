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
	if none, _ := NewStaffRepository(New(pool)).List(ctx, 999999); len(none) != 0 {
		t.Fatalf("unknown workspace should list nothing: %+v", none)
	}
	if list[0].SSN != "" {
		t.Fatal("List must not return SSN")
	}
}

// Get, Update and Delete stay inside the workspace; Delete keeps staff
// with time clock history; plain SSNs saved earlier get encrypted.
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
		SSN: "v1:sealed-jane", SSNLast4: "6789", TaxFileStatus: "not_filed",
		Wage: 18.5, Status: "active", State: "Texas", ZipCode: "78701",
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := repo.Get(ctx, ws.ID, jane.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SSN != "" || got.SSNLast4 != "6789" || got.Wage != 18.5 || got.State != "Texas" {
		t.Fatalf("Get: %+v", got)
	}
	if _, err := repo.Get(ctx, other.ID, jane.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get from another workspace: %v", err)
	}

	// Update without an SSN keeps the saved one.
	got.Role = "Manager"
	got.Wage = 22
	got.Status = "inactive"
	updated, err := repo.Update(ctx, got)
	if err != nil {
		t.Fatal(err)
	}
	var storedSSN string
	pool.QueryRow(ctx, "SELECT ssn FROM staff WHERE id = $1", jane.ID).Scan(&storedSSN)
	if updated.Role != "Manager" || updated.Wage != 22 || updated.Status != "inactive" ||
		updated.SSNLast4 != "6789" || storedSSN != "v1:sealed-jane" {
		t.Fatalf("update: %+v ssn=%q", updated, storedSSN)
	}
	// With an SSN it is replaced.
	got.SSN, got.SSNLast4 = "v1:sealed-new", "1111"
	if updated, _ = repo.Update(ctx, got); updated.SSNLast4 != "1111" {
		t.Fatalf("SSN not replaced: %+v", updated)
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
	// Failed foreign mutations must leave compensation and sealed identifiers intact.
	ownerStaff, err := repo.Get(ctx, ws.ID, jane.ID)
	if err != nil || ownerStaff.Wage != 22 || ownerStaff.SSN != "" || ownerStaff.SSNLast4 != "1111" {
		t.Fatal("foreign mutation changed owner staff or exposed sensitive data")
	}
	if err := pool.QueryRow(ctx, "SELECT ssn FROM staff WHERE id = $1 AND workspace_id = $2", jane.ID, ws.ID).Scan(&storedSSN); err != nil || storedSSN != "v1:sealed-new" {
		t.Fatal("foreign mutation changed stored identifier")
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

	// A plain SSN from before encryption is encrypted, once.
	if _, err := pool.Exec(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, ssn)
		VALUES ($1, 'Old', 'Row', 'Clerk', 'old@example.com', '987-65-4321'),
		       ($1, 'Blank', 'Row', 'Clerk', 'blank@example.com', '')`, ws.ID); err != nil {
		t.Fatal(err)
	}
	isSealed := func(s string) bool { return len(s) > 3 && s[:3] == "v1:" }
	seal := func(s string) (string, error) { return "v1:" + s, nil }
	last4 := func(s string) string { return s[len(s)-4:] }
	n, err := EncryptPlainSSNs(ctx, New(pool), isSealed, seal, last4)
	if err != nil || n != 2 {
		t.Fatalf("encrypt: n=%d err=%v", n, err)
	}
	var ssn, l4 *string
	pool.QueryRow(ctx, "SELECT ssn, ssn_last4 FROM staff WHERE email = 'old@example.com'").Scan(&ssn, &l4)
	if ssn == nil || *ssn != "v1:987-65-4321" || l4 == nil || *l4 != "4321" {
		t.Fatalf("old row: %v %v", ssn, l4)
	}
	pool.QueryRow(ctx, "SELECT ssn, ssn_last4 FROM staff WHERE email = 'blank@example.com'").Scan(&ssn, &l4)
	if ssn != nil || l4 != nil {
		t.Fatalf("blank SSN should become NULL: %v %v", ssn, l4)
	}
	if n, _ := EncryptPlainSSNs(ctx, New(pool), isSealed, seal, last4); n != 0 {
		t.Fatalf("second run changed %d rows", n)
	}
}
