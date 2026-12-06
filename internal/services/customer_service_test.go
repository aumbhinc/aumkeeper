package services

import (
	"context"
	"errors"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeCustomerRepo struct {
	created []domain.Customer
	err     error
}

func (f *fakeCustomerRepo) Create(_ context.Context, c domain.Customer) (domain.Customer, error) {
	if f.err != nil {
		return domain.Customer{}, f.err
	}
	c.ID = len(f.created) + 1
	f.created = append(f.created, c)
	return c, nil
}

func (f *fakeCustomerRepo) List(context.Context, int) ([]domain.Customer, error) {
	return f.created, nil
}

func TestCreateCustomerValidation(t *testing.T) {
	cases := map[string]struct {
		c     domain.Customer
		field string
	}{
		"no name or company": {domain.Customer{WorkspaceID: 1, Email: "a@b.co"}, "firstName"},
		"blank name":         {domain.Customer{WorkspaceID: 1, FirstName: "  ", LastName: " "}, "firstName"},
		"first name only":    {domain.Customer{WorkspaceID: 1, FirstName: "Ann"}, "lastName"},
		"last name only":     {domain.Customer{WorkspaceID: 1, LastName: "Lee", Company: "Acme"}, "firstName"},
		"bad email":          {domain.Customer{WorkspaceID: 1, Company: "Acme", Email: "acme.com"}, "email"},
		"email with name":    {domain.Customer{WorkspaceID: 1, Company: "Acme", Email: "Bob <bob@acme.com>"}, "email"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo := &fakeCustomerRepo{}
			_, err := NewCustomerService(repo).CreateCustomer(context.Background(), tc.c)
			var ce *CustomerError
			if !errors.As(err, &ce) || ce.Field != tc.field {
				t.Fatalf("want error on %q, got %v", tc.field, err)
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid customer must not be saved")
			}
		})
	}

	if _, err := NewCustomerService(&fakeCustomerRepo{}).CreateCustomer(context.Background(), domain.Customer{Company: "Acme"}); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("want ErrNoWorkspace, got %v", err)
	}
}

func TestCreateCustomerNormalizes(t *testing.T) {
	repo := &fakeCustomerRepo{}
	got, err := NewCustomerService(repo).CreateCustomer(context.Background(), domain.Customer{
		WorkspaceID: 1, FirstName: " Ann ", LastName: "Lee ", Email: " Ann@Example.COM ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstName != "Ann" || got.LastName != "Lee" || got.Email != "ann@example.com" || got.Status != "active" {
		t.Fatalf("not normalized: %+v", got)
	}

	// A company with no person's name and no email is fine.
	if _, err := NewCustomerService(repo).CreateCustomer(context.Background(), domain.Customer{WorkspaceID: 1, Company: "Acme"}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateCustomerDuplicateEmail(t *testing.T) {
	repo := &fakeCustomerRepo{err: repository.ErrDuplicate}
	_, err := NewCustomerService(repo).CreateCustomer(context.Background(), domain.Customer{WorkspaceID: 1, Company: "Acme", Email: "a@acme.com"})
	var ce *CustomerError
	if !errors.As(err, &ce) || ce.Field != "email" {
		t.Fatalf("want email error, got %v", err)
	}
}

func TestCustomerName(t *testing.T) {
	if got := CustomerName(domain.Customer{FirstName: "Ann", LastName: "Lee", Company: "Acme"}); got != "Ann Lee" {
		t.Errorf("got %q", got)
	}
	if got := CustomerName(domain.Customer{Company: "Acme"}); got != "Acme" {
		t.Errorf("got %q", got)
	}
}
