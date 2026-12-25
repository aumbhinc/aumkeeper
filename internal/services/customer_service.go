package services

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// CustomerRecentOrders is how many of a customer's latest orders their
// profile shows.
const CustomerRecentOrders = 5

// Customer field limits.
const (
	maxCustomerNotes = 2000
)

// Customer errors that are not about one field.
var (
	ErrCustomerNotFound  = errors.New("customer not found")
	ErrCustomerHasOrders = errors.New("this customer has orders, so they can't be deleted; mark them inactive instead")
)

type CustomerService struct {
	repo repository.CustomerRepository
}

func NewCustomerService(repo repository.CustomerRepository) *CustomerService {
	return &CustomerService{repo: repo}
}

// CustomerErrors maps a form field name ("firstName", "email", ...) to what
// is wrong with it, so the form can show every problem at once.
type CustomerErrors map[string]string

// customerFieldOrder is the order fields appear on the form.
var customerFieldOrder = []string{
	"firstName", "lastName", "company", "email", "phoneNumber",
	"street", "city", "state", "zipCode", "status", "notes",
}

func (e CustomerErrors) Error() string {
	for _, k := range customerFieldOrder {
		if msg, ok := e[k]; ok {
			return msg
		}
	}
	for _, msg := range e {
		return msg
	}
	return "invalid customer"
}

// CustomerName is how a customer is shown in lists: "First Last", or the
// company name when there is no person's name.
func CustomerName(c domain.Customer) string {
	if name := strings.TrimSpace(c.FirstName + " " + c.LastName); name != "" {
		return name
	}
	return c.Company
}

// normalizeCustomer trims and tidies c in place: single spaces in names,
// a lower-case email, a phone number in its country's one format.
func normalizeCustomer(c *domain.Customer, local currency.Local) {
	for _, f := range []*string{&c.FirstName, &c.LastName, &c.Company, &c.Street, &c.City} {
		*f = strings.Join(strings.Fields(*f), " ")
	}
	for _, f := range []*string{&c.Email, &c.PhoneNumber, &c.State, &c.ZipCode, &c.Status} {
		*f = strings.TrimSpace(*f)
	}
	c.Notes = strings.TrimSpace(c.Notes)
	c.Email = strings.ToLower(c.Email)
	if p, ok := local.Phone(c.PhoneNumber); ok {
		c.PhoneNumber = p
	}
	if c.Status == "" {
		c.Status = domain.CustomerActive
	}
	if c.PriceLevel != domain.PriceLevelWholesale {
		c.PriceLevel = domain.PriceLevelRetail
	}
}

// NormalizedCustomer returns c tidied the way saving it would.
func NormalizedCustomer(ctx context.Context, c domain.Customer) domain.Customer {
	normalizeCustomer(&c, currency.LocalFor(config.BusinessCountry(ctx)))
	return c
}

// validateCustomer checks every field of a normalized customer.
func validateCustomer(c domain.Customer, local currency.Local) CustomerErrors {
	errs := CustomerErrors{}
	set := func(field string) bool { _, ok := errs[field]; return ok }
	maxLen := func(field, v string, n int) {
		if !set(field) && utf8.RuneCountInString(v) > n {
			errs[field] = "Keep this under " + itoa(n) + " characters."
		}
	}

	// A person (first and last name), a company, or both.
	switch {
	case c.FirstName != "" && c.LastName == "":
		errs["lastName"] = "Enter a last name too, or leave both names empty for a company."
	case c.FirstName == "" && c.LastName != "":
		errs["firstName"] = "Enter a first name too, or leave both names empty for a company."
	case c.FirstName == "" && c.Company == "":
		errs["firstName"] = "Enter the customer's name or a company name."
	}
	maxLen("firstName", c.FirstName, maxNameLen)
	maxLen("lastName", c.LastName, maxNameLen)
	for field, v := range map[string]string{
		"company": c.Company, "email": c.Email, "street": c.Street, "city": c.City,
	} {
		maxLen(field, v, maxFieldLen)
	}
	maxLen("notes", c.Notes, maxCustomerNotes)

	// Email and phone are optional, but must be real when given.
	if c.Email != "" && !set("email") && !validEmail(c.Email) {
		errs["email"] = "Enter an email address such as name@example.com."
	}
	if c.PhoneNumber != "" {
		if _, ok := local.Phone(c.PhoneNumber); !ok {
			errs["phoneNumber"] = local.PhoneError
		}
	}
	if c.State != "" && !local.HasRegion(c.State) {
		errs["state"] = "Choose a " + strings.ToLower(local.RegionName) + " from the list."
	}
	if c.ZipCode != "" && !local.ValidPostal(c.ZipCode) {
		errs["zipCode"] = local.PostalError
	}
	if c.Status != domain.CustomerActive && c.Status != domain.CustomerInactive {
		errs["status"] = "Choose Active or Inactive."
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

// CreateCustomer validates and saves a new customer in c.WorkspaceID.
// Problems with the form are returned as CustomerErrors.
func (s *CustomerService) CreateCustomer(ctx context.Context, c domain.Customer) (domain.Customer, error) {
	if c.WorkspaceID <= 0 {
		return domain.Customer{}, ErrNoWorkspace
	}
	local := currency.LocalFor(config.BusinessCountry(ctx))
	normalizeCustomer(&c, local)
	if errs := validateCustomer(c, local); errs != nil {
		return domain.Customer{}, errs
	}
	created, err := s.repo.Create(ctx, c)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.Customer{}, CustomerErrors{"email": "A customer with this email already exists."}
	}
	return created, err
}

// GetCustomer returns one of the workspace's customers.
func (s *CustomerService) GetCustomer(ctx context.Context, workspaceID, id int) (domain.Customer, error) {
	if workspaceID <= 0 || id <= 0 {
		return domain.Customer{}, ErrCustomerNotFound
	}
	c, err := s.repo.Get(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Customer{}, ErrCustomerNotFound
	}
	return c, err
}

// UpdateCustomer validates and saves changes to c (matched on c.ID within
// c.WorkspaceID).
func (s *CustomerService) UpdateCustomer(ctx context.Context, c domain.Customer) (domain.Customer, error) {
	if c.WorkspaceID <= 0 {
		return domain.Customer{}, ErrNoWorkspace
	}
	if c.ID <= 0 {
		return domain.Customer{}, ErrCustomerNotFound
	}
	local := currency.LocalFor(config.BusinessCountry(ctx))
	normalizeCustomer(&c, local)
	if errs := validateCustomer(c, local); errs != nil {
		return domain.Customer{}, errs
	}
	out, err := s.repo.Update(ctx, c)
	switch {
	case errors.Is(err, repository.ErrDuplicate):
		return domain.Customer{}, CustomerErrors{"email": "Another customer already has this email."}
	case errors.Is(err, repository.ErrNotFound):
		return domain.Customer{}, ErrCustomerNotFound
	case errors.Is(err, repository.ErrEditConflict):
		return domain.Customer{}, ErrEditConflict
	}
	return out, err
}

// DeleteCustomer removes a customer who has no orders.
func (s *CustomerService) DeleteCustomer(ctx context.Context, workspaceID, id int) error {
	if workspaceID <= 0 || id <= 0 {
		return ErrCustomerNotFound
	}
	err := s.repo.Delete(ctx, workspaceID, id)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ErrCustomerNotFound
	case errors.Is(err, repository.ErrHasOrders):
		return ErrCustomerHasOrders
	}
	return err
}

// ListCustomers returns a workspace's customers ordered by name.
func (s *CustomerService) ListCustomers(ctx context.Context, workspaceID int) ([]domain.Customer, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}

// CustomerActivity sums up each customer's orders and invoices, keyed by
// customer ID. Customers with no orders are missing from the map.
func (s *CustomerService) CustomerActivity(ctx context.Context, workspaceID int) (map[int]domain.CustomerActivity, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.Activity(ctx, workspaceID, CustomerRecentOrders)
}

// CustomerPhotoSide is the longest edge, in pixels, of a stored customer photo.
const CustomerPhotoSide = 480

// SetCustomerPhoto checks data and stores it, resized, as the customer's
// photo, replacing any earlier one.
func (s *CustomerService) SetCustomerPhoto(ctx context.Context, workspaceID, customerID int, data []byte) error {
	if workspaceID <= 0 || customerID <= 0 {
		return ErrCustomerNotFound
	}
	if _, err := CheckProductImage(data); err != nil {
		return err
	}
	small, err := shrinkJPEG(data, CustomerPhotoSide)
	if err != nil {
		return &ImageError{"This picture could not be read. Try saving it again as a JPEG or PNG."}
	}
	if _, err := s.repo.SetPhoto(ctx, workspaceID, customerID, small); errors.Is(err, repository.ErrNotFound) {
		return ErrCustomerNotFound
	} else if err != nil {
		return err
	}
	return nil
}

// CustomerPhoto returns a customer's photo (a JPEG) and when it was set.
// ErrPhotoNotFound if the customer has none.
func (s *CustomerService) CustomerPhoto(ctx context.Context, workspaceID, customerID int) ([]byte, time.Time, error) {
	if workspaceID <= 0 || customerID <= 0 {
		return nil, time.Time{}, ErrPhotoNotFound
	}
	data, at, err := s.repo.Photo(ctx, workspaceID, customerID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, time.Time{}, ErrPhotoNotFound
	}
	return data, at, err
}

// CustomerPhotoVersions maps customer IDs with a photo to when it changed.
func (s *CustomerService) CustomerPhotoVersions(ctx context.Context, workspaceID int) (map[int]time.Time, error) {
	return s.repo.PhotoVersions(ctx, workspaceID)
}
