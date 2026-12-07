package services

import (
	"context"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeRepo struct {
	created []domain.Staff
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

func (f *fakeRepo) PayRates(context.Context, int) (map[int]domain.PayRate, error) {
	out := map[int]domain.PayRate{}
	for _, s := range f.created {
		out[s.ID] = domain.PayRate{StaffID: s.ID, Wage: s.Wage, Frequency: s.PaymentFrequency, Status: s.Status}
	}
	return out, nil
}

func valid() domain.Staff {
	return domain.Staff{WorkspaceID: 1, FirstName: "Jane", LastName: "Doe", Role: "Cashier", Email: "jane@example.com", PhoneNumber: "555"}
}

func TestCreateStaffValidation(t *testing.T) {
	cases := map[string]func(*domain.Staff){
		"first name": func(s *domain.Staff) { s.FirstName = "" },
		"last name":  func(s *domain.Staff) { s.LastName = "" },
		"email":      func(s *domain.Staff) { s.Email = "" },
		"job role":   func(s *domain.Staff) { s.Role = "" },
		"phone":      func(s *domain.Staff) { s.PhoneNumber = "" },
		"workspace":  func(s *domain.Staff) { s.WorkspaceID = 0 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := valid()
			mutate(&s)
			repo := &fakeRepo{}
			if _, err := NewStaffService(repo).CreateStaff(context.Background(), s); err == nil {
				t.Fatal("expected validation error")
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid staff must not be saved")
			}
		})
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
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want friendly duplicate error, got %v", err)
	}
}

func TestCreateStaffRejectsNegativeNumbers(t *testing.T) {
	for name, mutate := range map[string]func(*domain.Staff){
		"wage":       func(s *domain.Staff) { s.Wage = -1 },
		"dependents": func(s *domain.Staff) { s.DependentClaims = -1 },
	} {
		s := valid()
		mutate(&s)
		repo := &fakeRepo{}
		if _, err := NewStaffService(repo).CreateStaff(context.Background(), s); err == nil || len(repo.created) != 0 {
			t.Errorf("%s: negative value must be rejected and not saved (err=%v)", name, err)
		}
	}
}
