package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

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

// CreateStaff saves a new staff member in staff.WorkspaceID.
func (s *StaffService) CreateStaff(ctx context.Context, staff domain.Staff) (domain.Staff, error) {

	if staff.WorkspaceID <= 0 {
		return domain.Staff{}, ErrNoWorkspace
	}

	// ==============================
	// 1. REQUIRED SYSTEM FIELDS
	// ==============================

	if staff.FirstName == "" || staff.LastName == "" {
		return domain.Staff{}, fmt.Errorf("first name and last name required")
	}

	if staff.Email == "" {
		return domain.Staff{}, fmt.Errorf("email required")
	}

	if staff.Role == "" {
		return domain.Staff{}, fmt.Errorf("job role required")
	}

	if staff.PhoneNumber == "" {
		return domain.Staff{}, fmt.Errorf("phone number required")
	}

	if staff.Wage < 0 || math.IsNaN(staff.Wage) || math.IsInf(staff.Wage, 0) {
		return domain.Staff{}, fmt.Errorf("wage must be zero or more")
	}

	if staff.DependentClaims < 0 {
		return domain.Staff{}, fmt.Errorf("dependents claimed must be zero or more")
	}

	// ==============================
	// 2. SYSTEM-GENERATED FIELDS
	// ==============================

	if staff.EmployeeCode == "" {
		staff.EmployeeCode = generateEmployeeCode()
	}

	if staff.Status == "" {
		staff.Status = "active"
	}

	if staff.TaxFileStatus == "" {
		staff.TaxFileStatus = "not_filed"
	}

	// ==============================
	// 3. SAFE DEFAULTS
	// ==============================

	if staff.PaymentFrequency == "" {
		staff.PaymentFrequency = "monthly"
	}

	// ==============================
	// 4. CREATE TIMESTAMP SAFETY (optional override safety)
	// ==============================

	if staff.CreatedAt.IsZero() {
		staff.CreatedAt = time.Now()
	}

	// ==============================
	// 5. PERSIST
	// ==============================

	created, err := s.repo.Create(ctx, staff)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.Staff{}, fmt.Errorf("a staff member with this email already exists")
	}
	return created, err
}

// ListStaff returns a workspace's staff for directory views (no SSN or
// payroll fields).
func (s *StaffService) ListStaff(ctx context.Context, workspaceID int) ([]domain.Staff, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}

// Simple but safe generator (replace later with SKU service)
func generateEmployeeCode() string {
	return fmt.Sprintf("EMP-%d", time.Now().UnixNano())
}
