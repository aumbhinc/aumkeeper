package services

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// MyDayService gathers what one team member needs today: their clock
// status and their tasks, and for owners and admins, work to check.
type MyDayService struct {
	repo  repository.MyDayRepository
	tasks *TaskService
	clock *TimeClockService
	loc   *time.Location
}

func NewMyDayService(repo repository.MyDayRepository, tasks *TaskService, clock *TimeClockService, loc *time.Location) *MyDayService {
	if loc == nil {
		loc = time.UTC
	}
	return &MyDayService{repo: repo, tasks: tasks, clock: clock, loc: loc}
}

// ErrNoStaffRecord means the login isn't linked to a staff record and no
// staff record has its email.
var ErrNoStaffRecord = errors.New("no staff record for this login")

// ErrStaffInactive means the login's staff record is marked inactive, so it
// can't start a shift.
var ErrStaffInactive = errors.New("this staff record is inactive")

// MyDay is one person's day.
type MyDay struct {
	StaffID   int
	Name      string
	Role      string
	OnClock   bool
	Since     time.Time
	Tasks     []domain.Task // open: sent back first, then overdue, then by due date
	ToCheck   []domain.Task // owners and admins: work waiting to be checked
	Today     time.Time
	HasRecord bool
}

// Day loads acct's day. With no linked staff record, HasRecord is false
// and only ToCheck is filled (for owners and admins).
func (s *MyDayService) Day(ctx context.Context, acct domain.Account) (MyDay, error) {
	var d MyDay
	if acct.Workspace == nil {
		return d, ErrNoWorkspace
	}
	ws := acct.Workspace.ID
	d.Today = config.BusinessDate(time.Now(), config.BusinessLocation(ctx, s.loc))

	id, name, role, err := s.staffFor(ctx, acct)
	switch {
	case errors.Is(err, repository.ErrNotFound):
	case err != nil:
		return d, err
	default:
		d.StaffID, d.Name, d.Role, d.HasRecord = id, name, role, true
		if s.clock != nil {
			open, err := s.clock.OpenShifts(ctx, ws)
			if err != nil {
				return d, err
			}
			if e, ok := open[id]; ok {
				d.OnClock, d.Since = true, e.ClockIn
			}
		}
		if d.Tasks, err = s.tasks.ListTasks(ctx, ws, repository.TaskFilter{StaffID: id, Status: "open"}); err != nil {
			return d, err
		}
		domain.SortByUrgency(d.Tasks, d.Today)
	}
	if acct.CanManageTeam() {
		if d.ToCheck, err = s.tasks.ListTasks(ctx, ws, repository.TaskFilter{Status: domain.TaskSubmitted}); err != nil {
			return d, err
		}
	}
	return d, nil
}

// Clock clocks acct in or out on their own staff record.
func (s *MyDayService) Clock(ctx context.Context, acct domain.Account, in bool) error {
	if acct.Workspace == nil {
		return ErrNoWorkspace
	}
	id, _, _, err := s.staffFor(ctx, acct)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrNoStaffRecord
	}
	if err != nil {
		return err
	}
	if in {
		_, err = s.clock.ClockIn(ctx, acct.Workspace.ID, id)
		if errors.Is(err, ErrUnknownStaff) {
			// The record was just found, and only active staff can clock in.
			return ErrStaffInactive
		}
	} else {
		_, err = s.clock.ClockOut(ctx, acct.Workspace.ID, id)
	}
	return err
}

// staffFor finds the signed-in person's staff record: the one they signed
// in as on a store device, or the one linked to their login.
func (s *MyDayService) staffFor(ctx context.Context, acct domain.Account) (int, string, string, error) {
	if acct.IsStore() {
		name, role, err := s.repo.StaffByID(ctx, acct.Workspace.ID, acct.StoreStaffID)
		return acct.StoreStaffID, name, role, err
	}
	return s.repo.StaffForUser(ctx, acct.Workspace.ID, acct.User.ID, acct.User.Email)
}
