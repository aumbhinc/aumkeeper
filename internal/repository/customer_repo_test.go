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
func TestCustomerRepositoryIntegration(t *testing.T) {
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
	if _, err := pool.Exec(ctx, "TRUNCATE customers, users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	ws := newWorkspace(t, ctx, pool, "a@example.com")
	other := newWorkspace(t, ctx, pool, "b@example.com")
	repo := NewCustomerRepository(New(pool))

	ann := domain.Customer{
		WorkspaceID: ws.ID, FirstName: "Ann", LastName: "Lee", Company: "Acme",
		Email: "ann@acme.com", PhoneNumber: "555", Street: "1 Main St", City: "Austin",
		State: "Texas", ZipCode: "78701", Notes: "net 30", Status: "active",
	}
	created, err := repo.Create(ctx, ann)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == 0 || created.CreatedAt.IsZero() {
		t.Fatalf("id/timestamps not set: %+v", created)
	}
	// Two customers without email are fine; the same email twice is not.
	for _, c := range []domain.Customer{
		{WorkspaceID: ws.ID, Company: "Zeta Corp", Status: "active"},
		{WorkspaceID: ws.ID, Company: "Beta LLC", Status: "active"},
	} {
		if _, err := repo.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.Create(ctx, domain.Customer{WorkspaceID: ws.ID, Company: "X", Email: "ann@acme.com", Status: "active"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate email: want ErrDuplicate, got %v", err)
	}
	// Another workspace may have a customer with the same email.
	if _, err := repo.Create(ctx, domain.Customer{WorkspaceID: other.ID, Company: "Y", Email: "ann@acme.com", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	list, err := repo.List(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range list {
		names = append(names, c.LastName+c.Company)
	}
	want := []string{"Beta LLC", "LeeAcme", "Zeta Corp"}
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("order: got %v, want %v", names, want)
		}
	}
	if list[1] != (domain.Customer{ID: created.ID, WorkspaceID: ws.ID, FirstName: "Ann", LastName: "Lee", Company: "Acme",
		Email: "ann@acme.com", PhoneNumber: "555", Street: "1 Main St", City: "Austin", State: "Texas", ZipCode: "78701",
		Notes: "net 30", Status: "active", PriceLevel: domain.PriceLevelRetail, CreatedAt: list[1].CreatedAt, UpdatedAt: list[1].UpdatedAt}) {
		t.Fatalf("round trip mismatch: %+v", list[1])
	}

	_ = (*pgxpool.Pool)(nil)
}
