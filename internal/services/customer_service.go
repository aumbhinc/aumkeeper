package services

import (
	"context"
	"errors"
	"net/mail"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type CustomerService struct {
	repo repository.CustomerRepository
}

func NewCustomerService(repo repository.CustomerRepository) *CustomerService {
	return &CustomerService{repo: repo}
}

// CustomerError is a problem with one field of a new customer. Field is the
// form field name ("firstName", "email", ...) or "form" for the whole form.
type CustomerError struct {
	Field string
	Msg   string
}

func (e *CustomerError) Error() string { return e.Msg }

// CustomerName is how a customer is shown in lists: "First Last", or the
// company name when there is no person's name.
func CustomerName(c domain.Customer) string {
	if name := strings.TrimSpace(c.FirstName + " " + c.LastName); name != "" {
		return name
	}
	return c.Company
}

// CreateCustomer validates and saves a new customer in c.WorkspaceID.
// Validation problems are returned as *CustomerError.
func (s *CustomerService) CreateCustomer(ctx context.Context, c domain.Customer) (domain.Customer, error) {
	if c.WorkspaceID <= 0 {
		return domain.Customer{}, ErrNoWorkspace
	}

	for _, f := range []*string{
		&c.FirstName, &c.LastName, &c.Company, &c.Email, &c.PhoneNumber,
		&c.Street, &c.City, &c.State, &c.ZipCode, &c.Notes,
	} {
		*f = strings.TrimSpace(*f)
	}
	c.Email = strings.ToLower(c.Email)

	switch {
	case c.FirstName != "" && c.LastName == "":
		return domain.Customer{}, &CustomerError{"lastName", "Enter a last name too, or leave both names empty for a company."}
	case c.FirstName == "" && c.LastName != "":
		return domain.Customer{}, &CustomerError{"firstName", "Enter a first name too, or leave both names empty for a company."}
	case c.FirstName == "" && c.Company == "":
		return domain.Customer{}, &CustomerError{"firstName", "Enter the customer's name or a company name."}
	}

	if c.Email != "" {
		if a, err := mail.ParseAddress(c.Email); err != nil || a.Address != c.Email {
			return domain.Customer{}, &CustomerError{"email", "Enter a valid email address."}
		}
	}

	if c.Status == "" {
		c.Status = "active"
	}

	created, err := s.repo.Create(ctx, c)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.Customer{}, &CustomerError{"email", "A customer with this email already exists."}
	}
	return created, err
}

// ListCustomers returns a workspace's customers ordered by name.
func (s *CustomerService) ListCustomers(ctx context.Context, workspaceID int) ([]domain.Customer, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}
