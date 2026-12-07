package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/secure"
)

type fakeRepo struct {
	created []domain.Staff
	updated []domain.Staff
	err     error
}

func (f *fakeRepo) Create(_ context.Context, s domain.Staff) (domain.Staff, error) {
	if f.err != nil {
		return domain.Staff{}, f.err
	}
	s.ID = len(f.created) + 1
	f.created = append(f.created, s)
	return s, nil
}

func (f *fakeRepo) List(context.Context, int) ([]domain.Staff, error) { return f.created, nil }

func (f *fakeRepo) Get(_ context.Context, ws, id int) (domain.Staff, error) {
	for _, s := range f.created {
		if s.WorkspaceID == ws && s.ID == id {
			return s, nil
		}
	}
	return domain.Staff{}, repository.ErrNotFound
}

func (f *fakeRepo) Update(_ context.Context, s domain.Staff) (domain.Staff, error) {
	if f.err != nil {
		return domain.Staff{}, f.err
	}
	f.updated = append(f.updated, s)
	return s, nil
}

func (f *fakeRepo) Delete(context.Context, int, int) error { return f.err }

const testKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

func testCipher(t *testing.T) *secure.Cipher {
	t.Helper()
	c, err := secure.NewCipher(testKey)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func valid() domain.Staff {
	return domain.Staff{WorkspaceID: 1, FirstName: "Jane", LastName: "Doe", Role: "Cashier", Email: "jane@example.com", PhoneNumber: "555-123-4567"}
}

func TestCreateStaffValidation(t *testing.T) {
	cases := map[string]struct {
		field  string
		mutate func(*domain.Staff)
	}{
		"first name":    {"firstName", func(s *domain.Staff) { s.FirstName = "  " }},
		"last name":     {"lastName", func(s *domain.Staff) { s.LastName = "" }},
		"email missing": {"email", func(s *domain.Staff) { s.Email = "" }},
		"email no at":   {"email", func(s *domain.Staff) { s.Email = "jane.example.com" }},
		"email no dot":  {"email", func(s *domain.Staff) { s.Email = "jane@localhost" }},
		"email name":    {"email", func(s *domain.Staff) { s.Email = "Jane <jane@example.com>" }},
		"job role":      {"role", func(s *domain.Staff) { s.Role = "" }},
		"phone missing": {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "" }},
		"phone short":   {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "555" }},
		"phone letters": {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "555-CALL-NOW" }},
		"phone area 0":  {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "055-123-4567" }},
		"state":         {"state", func(s *domain.Staff) { s.State = "Texass" }},
		"zip":           {"zipCode", func(s *domain.Staff) { s.ZipCode = "7870" }},
		"ssn short":     {"ssn", func(s *domain.Staff) { s.SSN = "123-45-678" }},
		"ssn area 000":  {"ssn", func(s *domain.Staff) { s.SSN = "000-12-3456" }},
		"ssn area 9xx":  {"ssn", func(s *domain.Staff) { s.SSN = "912-34-5678" }},
		"ssn letters":   {"ssn", func(s *domain.Staff) { s.SSN = "123-45-678x" }},
		"dependents":    {"dependentClaims", func(s *domain.Staff) { s.DependentClaims = -1 }},
		"too many deps": {"dependentClaims", func(s *domain.Staff) { s.DependentClaims = 51 }},
		"negative wage": {"wage", func(s *domain.Staff) { s.Wage = -1 }},
		"huge wage":     {"wage", func(s *domain.Staff) { s.Wage = 1e12 }},
		"frequency":     {"paymentFrequency", func(s *domain.Staff) { s.PaymentFrequency = "daily" }},
		"status":        {"status", func(s *domain.Staff) { s.Status = "fired" }},
		"long first":    {"firstName", func(s *domain.Staff) { s.FirstName = strings.Repeat("a", 101) }},
		"long comments": {"comments", func(s *domain.Staff) { s.Comments = strings.Repeat("a", 2001) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := valid()
			c.mutate(&s)
			repo := &fakeRepo{}
			_, err := NewStaffService(repo).WithSSNCipher(testCipher(t)).CreateStaff(context.Background(), s)
			var errs StaffErrors
			if !errors.As(err, &errs) || errs[c.field] == "" {
				t.Fatalf("want an error on %s, got %v", c.field, err)
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid staff must not be saved")
			}
		})
	}

	if _, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{}); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("no workspace: %v", err)
	}
}

// Every problem is reported at once, not only the first.
func TestCreateStaffReportsAllProblems(t *testing.T) {
	_, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{WorkspaceID: 1})
	var errs StaffErrors
	if !errors.As(err, &errs) {
		t.Fatal(err)
	}
	for _, f := range []string{"firstName", "lastName", "role", "email", "phoneNumber"} {
		if errs[f] == "" {
			t.Errorf("missing error for %s", f)
		}
	}
	if err.Error() != errs["firstName"] {
		t.Errorf("Error() should be the first field's message, got %q", err.Error())
	}
}

func TestCreateStaffNormalizes(t *testing.T) {
	s := valid()
	s.FirstName = "  Mary   Ann "
	s.Email = " Jane@Example.COM "
	s.PhoneNumber = "+1 (555) 123.4567"
	s.Wage = 18.499
	repo := &fakeRepo{}
	got, err := NewStaffService(repo).CreateStaff(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstName != "Mary Ann" || got.Email != "jane@example.com" ||
		got.PhoneNumber != "555-123-4567" || got.Wage != 18.5 {
		t.Fatalf("not normalized: %+v", got)
	}
}

func TestCreateStaffDefaults(t *testing.T) {
	got, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), valid())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.EmployeeCode, "EMP-") || got.Status != "active" ||
		got.TaxFileStatus != "not_filed" || got.PaymentFrequency != "monthly" {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

func TestCreateStaffDuplicateEmail(t *testing.T) {
	_, err := NewStaffService(&fakeRepo{err: repository.ErrDuplicate}).CreateStaff(context.Background(), valid())
	var errs StaffErrors
	if !errors.As(err, &errs) || !strings.Contains(errs["email"], "already exists") {
		t.Fatalf("want friendly duplicate error on email, got %v", err)
	}
}

// The SSN reaches the repository only encrypted, with its last four digits.
func TestCreateStaffEncryptsSSN(t *testing.T) {
	c := testCipher(t)
	s := valid()
	s.SSN = "123456789"
	repo := &fakeRepo{}
	if _, err := NewStaffService(repo).WithSSNCipher(c).CreateStaff(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	saved := repo.created[0]
	if strings.Contains(saved.SSN, "6789") || !secure.IsSealed(saved.SSN) {
		t.Fatalf("SSN saved in the clear: %q", saved.SSN)
	}
	if plain, err := c.Open(saved.SSN); err != nil || plain != "123-45-6789" {
		t.Fatalf("decrypts to %q, %v", plain, err)
	}
	if saved.SSNLast4 != "6789" {
		t.Fatalf("last4 = %q", saved.SSNLast4)
	}
}

// Without an encryption key an SSN is refused, never stored in the clear.
func TestCreateStaffWithoutCipherRefusesSSN(t *testing.T) {
	s := valid()
	s.SSN = "123-45-6789"
	repo := &fakeRepo{}
	_, err := NewStaffService(repo).CreateStaff(context.Background(), s)
	var errs StaffErrors
	if !errors.As(err, &errs) || errs["ssn"] == "" || len(repo.created) != 0 {
		t.Fatalf("want SSN refused, got %v (saved %d)", err, len(repo.created))
	}
	// Without an SSN the record saves fine.
	if _, err := NewStaffService(repo).CreateStaff(context.Background(), valid()); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateStaff(t *testing.T) {
	repo := &fakeRepo{}
	svc := NewStaffService(repo).WithSSNCipher(testCipher(t))

	s := valid()
	s.ID = 7
	got, err := svc.UpdateStaff(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	// Blank SSN on an edit keeps the saved one: nothing is sent.
	if got.SSN != "" || got.SSNLast4 != "" || got.Status != "active" {
		t.Fatalf("blank SSN should stay blank, status default active: %+v", got)
	}

	s.SSN = "123-45-6789"
	got, _ = svc.UpdateStaff(context.Background(), s)
	if !secure.IsSealed(got.SSN) || got.SSNLast4 != "6789" {
		t.Fatalf("new SSN not encrypted: %+v", got)
	}

	s.Email = "bad"
	if _, err := svc.UpdateStaff(context.Background(), s); err == nil {
		t.Fatal("invalid update accepted")
	}

	repo.err = repository.ErrNotFound
	if _, err := svc.UpdateStaff(context.Background(), valid()); !errors.Is(err, ErrStaffNotFound) {
		t.Fatalf("not found: %v", err)
	}
}

func TestDeleteStaffErrors(t *testing.T) {
	for repoErr, want := range map[error]error{
		repository.ErrNotFound:       ErrStaffNotFound,
		repository.ErrHasTimeEntries: ErrStaffHasTimeEntries,
	} {
		if err := NewStaffService(&fakeRepo{err: repoErr}).DeleteStaff(context.Background(), 1, 1); !errors.Is(err, want) {
			t.Errorf("%v: got %v", repoErr, err)
		}
	}
}

func TestNormalizePhoneAndSSN(t *testing.T) {
	for in, want := range map[string]string{
		"5551234567": "555-123-4567", "(555) 123-4567": "555-123-4567",
		"1-555-123-4567": "555-123-4567", "555.123.4567": "555-123-4567",
	} {
		if got, ok := normalizePhone(in); !ok || got != want {
			t.Errorf("phone %q = %q, %v", in, got, ok)
		}
	}
	for in, want := range map[string]string{
		"123456789": "123-45-6789", "123-45-6789": "123-45-6789", "123 45 6789": "123-45-6789",
	} {
		if got, ok := normalizeSSN(in); !ok || got != want {
			t.Errorf("ssn %q = %q, %v", in, got, ok)
		}
	}
	for _, bad := range []string{"666-12-3456", "123-00-4567", "123-45-0000", "1234567890"} {
		if _, ok := normalizeSSN(bad); ok {
			t.Errorf("ssn %q accepted", bad)
		}
	}
}
