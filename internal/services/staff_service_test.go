package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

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

func (f *fakeRepo) CreateMany(_ context.Context, staff []domain.Staff) (int, int, error) {
	if f.err != nil {
		return 0, 0, f.err
	}
	added := 0
	for _, s := range staff {
		if slices.ContainsFunc(f.created, func(c domain.Staff) bool { return c.EmployeeCode == s.EmployeeCode }) {
			continue
		}
		added++
		s.ID = len(f.created) + 1
		f.created = append(f.created, s)
	}
	return added, len(f.created), nil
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
	_, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{WorkspaceID: 1, Email: "x", PhoneNumber: "5"})
	var errs StaffErrors
	if !errors.As(err, &errs) {
		t.Fatal(err)
	}
	for _, f := range []string{"firstName", "email", "phoneNumber"} {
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
		if got, ok := normalizePhone(in); !ok || got != want {
			t.Errorf("phone %q = %q, %v", in, got, ok)
		}
	}
}

// Only a name is needed (#1399). Nothing about pay is guessed.
func TestCreateStaffNameOnly(t *testing.T) {
	got, err := NewStaffService(&fakeRepo{}).CreateStaff(context.Background(), domain.Staff{WorkspaceID: 1, FirstName: "Ana"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != DefaultStaffRole || got.Email != "" || got.Wage != 0 || got.PaymentFrequency != "" {
		t.Fatalf("name only: %+v", got)
	}
}

func TestAddStaff(t *testing.T) {
	ctx := context.Background()
	repo := &fakeRepo{}
	svc := NewStaffService(repo)
	people := []domain.Staff{
		{FirstName: "Ana", Wage: 99, Email: "a@example.com", Status: "inactive", EmployeeCode: "X"},
		{FirstName: "Bo", LastName: "Li", Role: "Cook"},
		{FirstName: "Ana"},
	}
	added, _, err := svc.AddStaff(ctx, 1, "k1", people, false)
	if err != nil || added != 3 {
		t.Fatalf("added %d, %v: two people with one name on a form are both saved", added, err)
	}
	if a := repo.created[0]; a.Wage != 0 || a.Email != "" || a.Status != StaffActive || a.EmployeeCode == "X" || a.WorkspaceID != 1 {
		t.Fatalf("quick add set more than a name and job: %+v", a)
	}
	// The same form again adds nobody, and one changed name adds only them.
	if added, _, err = svc.AddStaff(ctx, 1, "k1", people, false); err != nil || added != 0 {
		t.Fatalf("form sent twice: added %d, %v", added, err)
	}
	if added, _, err = svc.AddStaff(ctx, 1, "k1", append(people, domain.Staff{FirstName: "Cy"}), false); err != nil || added != 1 {
		t.Fatalf("one more name on the form: added %d, %v", added, err)
	}
	// Another form with a name already on the list asks first.
	var same SameNameError
	if _, _, err = svc.AddStaff(ctx, 1, "k2", []domain.Staff{{FirstName: "bo", LastName: "LI"}, {FirstName: "Di"}}, false); !errors.As(err, &same) || len(same.Names) != 1 {
		t.Fatalf("same name: %v", err)
	}
	if len(repo.created) != 4 {
		t.Fatalf("something was saved while asking: %d", len(repo.created))
	}
	if added, _, err = svc.AddStaff(ctx, 1, "k2", []domain.Staff{{FirstName: "bo", LastName: "LI"}}, true); err != nil || added != 1 {
		t.Fatalf("confirmed same name: added %d, %v", added, err)
	}
	// One bad row saves nobody.
	var rows RowErrors
	if _, _, err = svc.AddStaff(ctx, 1, "k3", []domain.Staff{{FirstName: "Ed"}, {Role: "Cook"}}, false); !errors.As(err, &rows) || rows[1] == "" || rows[0] != "" {
		t.Fatalf("bad row: %v", err)
	}
	if _, _, err = svc.AddStaff(ctx, 1, "k4", make([]domain.Staff, MaxQuickStaff+1), false); !errors.Is(err, ErrTooManyStaff) {
		t.Fatalf("too many: %v", err)
	}
	if _, _, err = svc.AddStaff(ctx, 0, "k5", []domain.Staff{{FirstName: "Ed"}}, false); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("no workspace: %v", err)
	}
	if len(repo.created) != 5 {
		t.Fatalf("saved %d people, want 5", len(repo.created))
	}
}
