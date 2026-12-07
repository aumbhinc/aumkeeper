package services

import (
	"context"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// DashboardRecentShifts is how many recent shifts the dashboard lists.
const DashboardRecentShifts = 8

// DashboardService gathers a workspace's overview from the staff, time
// clock, customer and team data.
type DashboardService struct {
	counts repository.DashboardRepository
	clock  *TimeClockService
	loc    *time.Location
	now    func() time.Time
}

func NewDashboardService(counts repository.DashboardRepository, clock *TimeClockService, loc *time.Location) *DashboardService {
	if loc == nil {
		loc = time.UTC
	}
	return &DashboardService{counts: counts, clock: clock, loc: loc, now: time.Now}
}

// Overview is everything the dashboard shows.
type Overview struct {
	Now      time.Time // in Location
	Location *time.Location
	Counts   repository.DashboardCounts
	// OnClock are the staff with an open shift, as on the time clock board.
	OnClock []StaffClockStatus
	// Week is this week's timesheet (Monday to Sunday).
	Week Timesheet
	// Recent are the latest shifts, newest first.
	Recent []domain.TimeEntry
}

func (s *DashboardService) Overview(ctx context.Context, workspaceID int) (Overview, error) {
	if workspaceID <= 0 {
		return Overview{}, ErrNoWorkspace
	}
	now := s.now().In(s.loc)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, s.loc)

	counts, err := s.counts.Counts(ctx, workspaceID, monthStart, now)
	if err != nil {
		return Overview{}, err
	}
	board, err := s.clock.Board(ctx, workspaceID)
	if err != nil {
		return Overview{}, err
	}
	week, err := s.clock.WeeklyTimesheet(ctx, workspaceID, now, s.loc)
	if err != nil {
		return Overview{}, err
	}

	o := Overview{Now: now, Location: s.loc, Counts: counts, Week: week}
	for _, st := range board.Staff {
		if st.OpenShift != nil {
			o.OnClock = append(o.OnClock, st)
		}
	}
	o.Recent = board.Recent
	if len(o.Recent) > DashboardRecentShifts {
		o.Recent = o.Recent[:DashboardRecentShifts]
	}
	return o, nil
}
