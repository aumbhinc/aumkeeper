package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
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

func valid() domain.Staff {
	return domain.Staff{WorkspaceID: 1, FirstName: "Jane", LastName: "Doe", Role: "Cashier", Email: "jane@example.com", PhoneNumber: "555-123-4567"}
}

func TestCreateStaffValidation(t *testing.T) {
	cases := map[string]struct {
		field  string
		mutate func(*domain.Staff)
	}{
		"first name":    {"firstName", func(s *domain.Staff) { s.FirstName = "  " }},
		"email no at":   {"email", func(s *domain.Staff) { s.Email = "jane.example.com" }},
		"email no dot":  {"email", func(s *domain.Staff) { s.Email = "jane@localhost" }},
		"email name":    {"email", func(s *domain.Staff) { s.Email = "Jane <jane@example.com>" }},
		"phone short":   {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "555" }},
		"phone letters": {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "555-CALL-NOW" }},
		"phone area 0":  {"phoneNumber", func(s *domain.Staff) { s.PhoneNumber = "055-123-4567" }},
		"state":         {"state", func(s *domain.Staff) { s.State = "Texass" }},
		"zip":           {"zipCode", func(s *domain.Staff) { s.ZipCode = "7870" }},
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
			_, err := NewStaffService(repo).CreateStaff(context.Background(), s)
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
	_, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{
		WorkspaceID: 1, Email: "jane@", PhoneNumber: "12", ZipCode: "787"})
	var errs StaffErrors
	if !errors.As(err, &errs) {
		t.Fatal(err)
	}
	for _, f := range []string{"firstName", "email", "phoneNumber", "zipCode"} {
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
		got.TaxFileStatus != "not_filed" || got.PaymentFrequency != "" {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

// A name is enough, and nothing else is made up.
func TestCreateStaffNameOnly(t *testing.T) {
	got, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{WorkspaceID: 1, FirstName: "Maria"})
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstName != "Maria" || got.LastName != "" || got.Role != "" || got.Email != "" || got.PhoneNumber != "" ||
		got.Wage != 0 || got.PaymentFrequency != "" || got.Status != StaffActive {
		t.Fatalf("saved %+v", got)
	}
}

// The key covers what was typed: the same form twice matches, a different
// name on the same form does not.
func TestStaffRequestKey(t *testing.T) {
	create := func(key, name string) string {
		t.Helper()
		got, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{WorkspaceID: 1, FirstName: name, RequestKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return got.RequestKey
	}
	maria := create("0123456789abcdef", "Maria")
	if maria == "" || maria != create("0123456789abcdef", " Maria ") {
		t.Error("the same form sent twice should keep its key")
	}
	if maria == create("0123456789abcdef", "Jose") || maria == create("fedcba9876543210", "Maria") {
		t.Error("another name or another form should have another key")
	}
	if create("", "Maria") != "" {
		t.Error("no form key means no repeat check")
	}
}

// Control characters, broken UTF-8 and direction overrides are refused with
// a message on the field; Postgres would fail on the first two.
func TestStaffHiddenCharacters(t *testing.T) {
	fields := map[string]func(*domain.Staff, string){
		"firstName":  func(s *domain.Staff, v string) { s.FirstName = v },
		"middleName": func(s *domain.Staff, v string) { s.MiddleName = v },
		"lastName":   func(s *domain.Staff, v string) { s.LastName = v },
		"role":       func(s *domain.Staff, v string) { s.Role = v },
		"email":      func(s *domain.Staff, v string) { s.Email = v + "@example.com" },
		"street":     func(s *domain.Staff, v string) { s.Street = v },
		"city":       func(s *domain.Staff, v string) { s.City = v },
		"comments":   func(s *domain.Staff, v string) { s.Comments = v },
	}
	for field, set := range fields {
		for _, bad := range []string{"a\x00b", "a\x07b", "a\xffb", "a\uFFFDb", "a\u202eb", "a\u2067b"} {
			s := valid()
			set(&s, bad)
			repo := &fakeRepo{}
			_, err := NewStaffService(repo).CreateStaff(context.Background(), s)
			var errs StaffErrors
			if !errors.As(err, &errs) || !strings.Contains(errs[field], "hidden characters") || len(repo.created) != 0 {
				t.Errorf("%s %q: %v", field, bad, err)
			}
			if _, err := NewStaffService(repo).UpdateStaff(context.Background(), s); !errors.As(err, &errs) || len(repo.updated) != 0 {
				t.Errorf("update %s %q: %v", field, bad, err)
			}
		}
	}
	// Ordinary names in any script, and notes of several lines, are fine.
	s := valid()
	s.FirstName, s.LastName, s.Comments = "José", "سارة", "Nights only.\r\n\tHas a key."
	if _, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), s); err != nil {
		t.Errorf("ordinary text refused: %v", err)
	}
}

func TestCreateStaffDuplicateEmail(t *testing.T) {
	_, err := NewStaffService(&fakeRepo{err: repository.ErrDuplicate}).CreateStaff(context.Background(), valid())
	var errs StaffErrors
	if !errors.As(err, &errs) || !strings.Contains(errs["email"], "already exists") {
		t.Fatalf("want friendly duplicate error on email, got %v", err)
	}
}

func TestUpdateStaff(t *testing.T) {
	repo := &fakeRepo{}
	svc := NewStaffService(repo)

	s := valid()
	s.ID = 7
	got, err := svc.UpdateStaff(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 7 || got.Status != "active" {
		t.Fatalf("updated staff defaults: %+v", got)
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

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{
		"5551234567": "555-123-4567", "(555) 123-4567": "555-123-4567",
		"1-555-123-4567": "555-123-4567", "555.123.4567": "555-123-4567",
	} {
		if got, ok := currency.LocalFor("US").Phone(in); !ok || got != want {
			t.Errorf("phone %q = %q, %v", in, got, ok)
		}
	}
}

// An employee in Nepal is checked by Nepal's rules, and saved with a number
// that can be called; an American business refuses the same record (#1551).
func TestCreateStaffByCountry(t *testing.T) {
	s := valid()
	s.PhoneNumber, s.State, s.ZipCode = "9812345678", "Bagmati", "44600"
	repo := &fakeRepo{}
	got, err := NewStaffService(repo).CreateStaff(config.WithBusinessCountry(context.Background(), "NP"), s)
	if err != nil || got.PhoneNumber != "+977 9812345678" {
		t.Fatalf("in Nepal: %+v, %v", got, err)
	}
	// 981 could be an American area code, so there only the province is wrong.
	var se StaffErrors
	if _, err := NewStaffService(repo).CreateStaff(context.Background(), s); !errors.As(err, &se) || se["state"] == "" {
		t.Fatalf("in the United States: %v", err)
	}
}
