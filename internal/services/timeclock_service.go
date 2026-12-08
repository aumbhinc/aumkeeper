package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// User-facing time clock errors.
var (
	ErrAlreadyClockedIn = errors.New("this staff member is already clocked in")
	ErrNotClockedIn     = errors.New("this staff member is not clocked in")
	ErrUnknownStaff     = errors.New("staff member not found")
)

// RecentShiftLimit is how many shifts the time clock activity log shows.
const RecentShiftLimit = 25

// TimeClockService records clock-in / clock-out for staff.
type TimeClockService struct {
	staff   repository.StaffRepository
	entries repository.TimeEntryRepository
	now     func() time.Time
}

func NewTimeClockService(staff repository.StaffRepository, entries repository.TimeEntryRepository) *TimeClockService {
	return &TimeClockService{staff: staff, entries: entries, now: time.Now}
}

// StaffClockStatus is one row of the time clock board.
type StaffClockStatus struct {
	StaffID int
	Name    string
	Role    string
	// OpenShift is the current shift, or nil when clocked out.
	OpenShift *domain.TimeEntry
}

// Board is everything the time clock page shows.
type Board struct {
	Staff  []StaffClockStatus
	Recent []domain.TimeEntry
}

func (s *TimeClockService) ClockIn(ctx context.Context, workspaceID, staffID int) (domain.TimeEntry, error) {
	if staffID <= 0 || workspaceID <= 0 {
		return domain.TimeEntry{}, ErrUnknownStaff
	}
	e, err := s.entries.ClockIn(ctx, workspaceID, staffID, s.now())
	return e, translateClockErr(err)
}

func (s *TimeClockService) ClockOut(ctx context.Context, workspaceID, staffID int) (domain.TimeEntry, error) {
	if staffID <= 0 || workspaceID <= 0 {
		return domain.TimeEntry{}, ErrUnknownStaff
	}
	e, err := s.entries.ClockOut(ctx, workspaceID, staffID, s.now())
	return e, translateClockErr(err)
}

// OpenShifts returns the workspace's open shifts, keyed by staff ID.
func (s *TimeClockService) OpenShifts(ctx context.Context, workspaceID int) (map[int]domain.TimeEntry, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.entries.OpenShifts(ctx, workspaceID)
}

// Board lists a workspace's active staff with their clock status plus
// recent shifts.
func (s *TimeClockService) Board(ctx context.Context, workspaceID int) (Board, error) {
	if workspaceID <= 0 {
		return Board{}, ErrNoWorkspace
	}
	staff, err := s.staff.List(ctx, workspaceID)
	if err != nil {
		return Board{}, err
	}
	open, err := s.entries.OpenShifts(ctx, workspaceID)
	if err != nil {
		return Board{}, err
	}
	recent, err := s.entries.Recent(ctx, workspaceID, RecentShiftLimit)
	if err != nil {
		return Board{}, err
	}

	b := Board{Recent: recent}
	for _, st := range staff {
		shift, onClock := open[st.ID]
		// Inactive staff are hidden unless they are still on the clock,
		// so an open shift can always be closed.
		if st.Status != "" && st.Status != "active" && !onClock {
			continue
		}
		row := StaffClockStatus{
			StaffID: st.ID,
			Name:    strings.Join(strings.Fields(st.FirstName+" "+st.MiddleName+" "+st.LastName), " "),
			Role:    st.Role,
		}
		if onClock {
			row.OpenShift = &shift
		}
		b.Staff = append(b.Staff, row)
	}
	return b, nil
}

func translateClockErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, repository.ErrAlreadyClockedIn):
		return ErrAlreadyClockedIn
	case errors.Is(err, repository.ErrNotClockedIn):
		return ErrNotClockedIn
	case errors.Is(err, repository.ErrNotFound):
		return ErrUnknownStaff
	default:
		return fmt.Errorf("time clock: %w", err)
	}
}
