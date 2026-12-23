package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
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
	if staff.CreatedAt.IsZero() {
		staff.CreatedAt = time.Now()
	}

	created, err := s.repo.Create(ctx, staff)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.Staff{}, StaffErrors{"email": "A staff member with this email already exists."}
	}
	return created, err
}

// MaxQuickStaff is how many people one quick add form can hold.
const MaxQuickStaff = 50

// SameNameError is returned by AddStaff when people with these names are
// already on the active staff list, so the owner can say whether they are
// different people.
type SameNameError struct{ Names []string }

func (e SameNameError) Error() string {
	return "already on the staff list: " + strings.Join(e.Names, ", ")
}

// AddStaff saves people from the quick add form: only a name is needed.
// They get no account, no permissions and no pay; that all comes later and
// on purpose. key identifies the form, so a double tap adds each person
// once. A problem with a row is returned as RowErrors and nothing is saved.
func (s *StaffService) AddStaff(ctx context.Context, workspaceID int, key string, people []domain.Staff, sameNameOK bool) (added, lastID int, err error) {
	if workspaceID <= 0 {
		return 0, 0, ErrNoWorkspace
	}
	if len(people) == 0 {
		return 0, 0, RowErrors{0: "Enter a name."}
	}
	if len(people) > MaxQuickStaff {
		return 0, 0, ErrTooManyStaff
	}
	rows := make([]domain.Staff, len(people))
	bad, seen := RowErrors{}, map[string]int{}
	for i, p := range people {
		// Copy only what the form may set.
		row := domain.Staff{WorkspaceID: workspaceID, FirstName: p.FirstName, MiddleName: p.MiddleName,
			LastName: p.LastName, Role: p.Role, Status: StaffActive, TaxFileStatus: "not_filed"}
		normalizeStaff(&row)
		if errs := validateStaff(row); errs != nil {
			bad[i] = errs.Error()
		}
		name := strings.ToLower(StaffName(row))
		seen[name]++
		row.EmployeeCode = formEmployeeCode(key, name, seen[name])
		rows[i] = row
	}
	if len(bad) > 0 {
		return 0, 0, bad
	}
	if !sameNameOK {
		same, err := s.sameNames(ctx, workspaceID, rows)
		if err != nil {
			return 0, 0, err
		}
		if len(same) > 0 {
			return 0, 0, SameNameError{Names: same}
		}
	}
	return s.repo.CreateMany(ctx, rows)
}

// sameNames lists the rows' names that active staff already have, leaving
// out rows this same form has already saved.
func (s *StaffService) sameNames(ctx context.Context, workspaceID int, rows []domain.Staff) ([]string, error) {
	current, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	names, codes := map[string]bool{}, map[string]bool{}
	for _, c := range current {
		codes[c.EmployeeCode] = true
	}
	mine := map[string]bool{}
	for _, r := range rows {
		mine[r.EmployeeCode] = true
	}
	for _, c := range current {
		if c.Status != StaffInactive && !mine[c.EmployeeCode] {
			names[strings.ToLower(StaffName(c))] = true
		}
	}
	var same []string
	for _, r := range rows {
		if n := StaffName(r); names[strings.ToLower(n)] && !codes[r.EmployeeCode] && !contains(same, n) {
			same = append(same, n)
		}
	}
	return same, nil
}

// RowErrors says what is wrong with rows of a list, by position.
type RowErrors map[int]string

func (e RowErrors) Error() string { return "some rows need fixing" }

// ErrTooManyStaff is returned for a list over the limit.
var ErrTooManyStaff = errors.New("too many staff in one list")

// StaffName is a staff member's full name.
func StaffName(s domain.Staff) string {
	return strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " ")
}

// SplitStaffName reads a name typed in one box: the first word is the first
// name and the rest the last name, which may be blank.
func SplitStaffName(name string) (first, last string) {
	first, last, _ = strings.Cut(strings.Join(strings.Fields(name), " "), " ")
	return first, last
}

// formEmployeeCode is the employee code for the nth person called name on
// one form. The same form gives the same code, and codes are unique in a
// workspace, so a form sent twice cannot add anyone twice.
func formEmployeeCode(key, name string, n int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d", key, name, n))
	return "EMP-" + strings.ToUpper(hex.EncodeToString(sum[:6]))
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

	normalizeStaff(&staff)
	if staff.Status == "" {
		staff.Status = StaffActive
	}
	if errs := validateStaff(staff); errs != nil {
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

// Simple but safe generator (replace later with SKU service)
func generateEmployeeCode() string {
	return fmt.Sprintf("EMP-%d", time.Now().UnixNano())
}
