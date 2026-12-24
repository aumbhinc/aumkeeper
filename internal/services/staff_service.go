package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type StaffService struct {
	repo repository.StaffRepository
}

func NewStaffService(repo repository.StaffRepository) *StaffService {
	return &StaffService{repo: repo}
}

// ErrNoWorkspace is returned when a staff operation has no workspace.
var ErrNoWorkspace = errors.New("no workspace")

// ErrStaffNotFound is returned for a staff ID outside the workspace.
var ErrStaffNotFound = errors.New("staff member not found")

// ErrStaffHasTimeEntries is returned when deleting staff who have time
// clock history; mark them inactive instead.
var ErrStaffHasTimeEntries = errors.New("staff member has time clock history")

// CreateStaff validates and saves a new staff member in staff.WorkspaceID.
// Problems with the input are returned as StaffErrors.
func (s *StaffService) CreateStaff(ctx context.Context, staff domain.Staff) (domain.Staff, error) {
	if staff.WorkspaceID <= 0 {
		return domain.Staff{}, ErrNoWorkspace
	}

	local := currency.LocalFor(config.BusinessCountry(ctx))
	normalizeStaff(&staff, local)
	if errs := validateStaff(staff, local); errs != nil {
		return domain.Staff{}, errs
	}
	if staff.RequestKey != "" {
		staff.RequestKey = staffRequestKey(staff)
	}

	// System-generated fields and defaults. The pay frequency is not
	// guessed: a wage of 15 saved as monthly would pay $15 a month.
	if staff.EmployeeCode == "" {
		staff.EmployeeCode = generateEmployeeCode()
	}
	if staff.Status == "" {
		staff.Status = StaffActive
	}
	if staff.TaxFileStatus == "" {
		staff.TaxFileStatus = "not_filed"
	}
	if staff.CreatedAt.IsZero() {
		staff.CreatedAt = time.Now()
	}

	created, err := s.repo.Create(ctx, staff)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.Staff{}, StaffErrors{"email": "A staff member with this email already exists."}
	}
	return created, err
}

// GetStaff returns a staff member in the workspace.
func (s *StaffService) GetStaff(ctx context.Context, workspaceID, id int) (domain.Staff, error) {
	if workspaceID <= 0 {
		return domain.Staff{}, ErrNoWorkspace
	}
	staff, err := s.repo.Get(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Staff{}, ErrStaffNotFound
	}
	return staff, err
}

// UpdateStaff validates and saves changes to an existing staff member
// (staff.ID in staff.WorkspaceID).
// Problems with the input are returned as StaffErrors.
func (s *StaffService) UpdateStaff(ctx context.Context, staff domain.Staff) (domain.Staff, error) {
	if staff.WorkspaceID <= 0 {
		return domain.Staff{}, ErrNoWorkspace
	}

	local := currency.LocalFor(config.BusinessCountry(ctx))
	normalizeStaff(&staff, local)
	if staff.Status == "" {
		staff.Status = StaffActive
	}
	if errs := validateStaff(staff, local); errs != nil {
		return domain.Staff{}, errs
	}

	updated, err := s.repo.Update(ctx, staff)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return domain.Staff{}, ErrStaffNotFound
	case errors.Is(err, repository.ErrDuplicate):
		return domain.Staff{}, StaffErrors{"email": "A staff member with this email already exists."}
	}
	return updated, err
}

// DeleteStaff removes a staff member who has no time clock history.
func (s *StaffService) DeleteStaff(ctx context.Context, workspaceID, id int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	err := s.repo.Delete(ctx, workspaceID, id)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ErrStaffNotFound
	case errors.Is(err, repository.ErrHasTimeEntries):
		return ErrStaffHasTimeEntries
	}
	return err
}

// ListStaff returns a workspace's staff directory.
func (s *StaffService) ListStaff(ctx context.Context, workspaceID int) ([]domain.Staff, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}

// staffRequestKey ties the form's one-time key to everything typed: sending
// the same form twice adds one person. Changing anything and sending it
// again adds another, so a corrected wage is never quietly dropped.
func staffRequestKey(s domain.Staff) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q", []string{
		s.RequestKey, s.FirstName, s.MiddleName, s.LastName, s.Role, s.Email, s.PhoneNumber,
		s.Street, s.City, s.State, s.ZipCode, itoa(s.DependentClaims), fmt.Sprint(s.Wage), s.PaymentFrequency, s.Comments,
	})))
	return hex.EncodeToString(sum[:])
}

// Simple but safe generator (replace later with SKU service)
func generateEmployeeCode() string {
	return fmt.Sprintf("EMP-%d", time.Now().UnixNano())
}
