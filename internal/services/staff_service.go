package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/secure"
)

type StaffService struct {
	repo   repository.StaffRepository
	cipher *secure.Cipher // nil: SSNs cannot be saved
}

func NewStaffService(repo repository.StaffRepository) *StaffService {
	return &StaffService{repo: repo}
}

// WithSSNCipher sets the cipher used to encrypt SSNs before they are
// saved. Without one, a staff record with an SSN is refused.
func (s *StaffService) WithSSNCipher(c *secure.Cipher) *StaffService {
	s.cipher = c
	return s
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

	normalizeStaff(&staff)
	if errs := validateStaff(staff); errs != nil {
		return domain.Staff{}, errs
	}
	if err := s.sealSSN(&staff); err != nil {
		return domain.Staff{}, err
	}

	// System-generated fields and defaults.
	if staff.EmployeeCode == "" {
		staff.EmployeeCode = generateEmployeeCode()
	}
	if staff.Status == "" {
		staff.Status = StaffActive
	}
	if staff.TaxFileStatus == "" {
		staff.TaxFileStatus = "not_filed"
	}
	if staff.PaymentFrequency == "" {
		staff.PaymentFrequency = "monthly"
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

// GetStaff returns one staff member of a workspace, without the SSN
// (SSNLast4 is set instead).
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
// (staff.ID in staff.WorkspaceID). A blank SSN keeps the saved one.
// Problems with the input are returned as StaffErrors.
func (s *StaffService) UpdateStaff(ctx context.Context, staff domain.Staff) (domain.Staff, error) {
	if staff.WorkspaceID <= 0 {
		return domain.Staff{}, ErrNoWorkspace
	}

	normalizeStaff(&staff)
	if staff.Status == "" {
		staff.Status = StaffActive
	}
	if errs := validateStaff(staff); errs != nil {
		return domain.Staff{}, errs
	}
	if err := s.sealSSN(&staff); err != nil {
		return domain.Staff{}, err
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

// ListStaff returns a workspace's staff for directory views (no SSN or
// payroll fields).
func (s *StaffService) ListStaff(ctx context.Context, workspaceID int) ([]domain.Staff, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}

// sealSSN replaces a validated plain SSN with its encrypted form and sets
// SSNLast4. A blank SSN is left blank.
func (s *StaffService) sealSSN(staff *domain.Staff) error {
	if staff.SSN == "" {
		staff.SSNLast4 = ""
		return nil
	}
	if s.cipher == nil {
		return StaffErrors{"ssn": "SSNs can't be saved yet: SSN encryption is not set up on this server. Leave it blank for now."}
	}
	sealed, err := s.cipher.Seal(staff.SSN)
	if err != nil {
		return fmt.Errorf("encrypt SSN: %w", err)
	}
	staff.SSNLast4 = SSNLast4(staff.SSN)
	staff.SSN = sealed
	return nil
}

// Simple but safe generator (replace later with SKU service)
func generateEmployeeCode() string {
	return fmt.Sprintf("EMP-%d", time.Now().UnixNano())
}
