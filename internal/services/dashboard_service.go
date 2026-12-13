package services

import (
	"context"
	"log"
	"sync"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

const (
	// DashboardRecentOrders is how many recent orders the dashboard lists.
	DashboardRecentOrders = 5
	// LongShift is how long a shift can stay open before the dashboard
	// asks whether someone forgot to clock out.
	LongShift = domain.LongShift
)

// DashboardService gathers a workspace's overview from the sales, staff,
// time clock, customer and team data.
type DashboardService struct {
	repo  repository.DashboardRepository
	clock *TimeClockService
	loc   *time.Location
	now   func() time.Time
}

func NewDashboardService(repo repository.DashboardRepository, clock *TimeClockService, loc *time.Location) *DashboardService {
	if loc == nil {
		loc = time.UTC
	}
	return &DashboardService{repo: repo, clock: clock, loc: loc, now: time.Now}
}

// Overview is everything the dashboard shows. Sections that fail to load
// are marked, so the rest of the page still works.
type Overview struct {
	Now      time.Time // in Location
	Location *time.Location
	Counts   repository.DashboardCounts

	// Money is set when sales and invoices were asked for (owners and
	// admins); MoneyFailed when they could not be loaded.
	Money        bool
	MoneyFailed  bool
	Business     repository.DashboardBusiness
	RecentOrders []repository.DashboardOrder
	Profit       *repository.ProfitSnapshot

	// OnClock are the staff with an open shift, as on the time clock.
	OnClock     []StaffClockStatus
	LongShifts  int // open longer than LongShift
	ClockFailed bool
}

// DismissFirstRun hides the first-run guide for the workspace.
func (s *DashboardService) DismissFirstRun(ctx context.Context, workspaceID int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	return s.repo.DismissFirstRun(ctx, workspaceID)
}

// SetLifecycleStage saves the owner's explicit business stage or clears it
// when an empty stage is provided.
func (s *DashboardService) SetLifecycleStage(ctx context.Context, workspaceID, userID int, stage string) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	return s.repo.SetLifecycleStage(ctx, workspaceID, userID, stage)
}

// Overview loads the dashboard. withMoney adds sales, invoices and recent
// orders. Only the counts are required: if they fail, so does the call.
func (s *DashboardService) Overview(ctx context.Context, workspaceID int, withMoney bool) (Overview, error) {
	if workspaceID <= 0 {
		return Overview{}, ErrNoWorkspace
	}
	loc := config.BusinessLocation(ctx, s.loc)
	now := s.now().In(loc)
	today := config.BusinessDate(now, loc)
	monthStart := today.AddDate(0, 0, 1-today.Day())
	prevStart := monthStart.AddDate(0, -1, 0)
	prevEnd := prevStart.AddDate(0, 0, today.Day()-1)
	if last := monthStart.AddDate(0, 0, -1); prevEnd.After(last) {
		prevEnd = last // e.g. March 31 compares with February 28
	}

	o := Overview{Now: now, Location: loc, Money: withMoney}
	var (
		wg        sync.WaitGroup
		countsErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		o.Counts, countsErr = s.repo.Counts(ctx, workspaceID, today)
	}()
	go func() {
		defer wg.Done()
		board, err := s.clock.Board(ctx, workspaceID)
		if err != nil {
			log.Printf("❌ dashboard time clock (workspace %d): %v", workspaceID, err)
			o.ClockFailed = true
			return
		}
		for _, st := range board.Staff {
			if st.OpenShift != nil {
				o.OnClock = append(o.OnClock, st)
				if st.OpenShift.Duration(now) >= LongShift {
					o.LongShifts++
				}
			}
		}
	}()
	if withMoney {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reader, ok := s.repo.(interface {
				Profit(context.Context, int, time.Time, time.Time) (repository.ProfitSnapshot, error)
			})
			if !ok {
				return
			}
			p, err := reader.Profit(ctx, workspaceID, monthStart, today)
			if err != nil {
				log.Printf("dashboard profit (workspace %d): %v", workspaceID, err)
				return
			}
			o.Profit = &p
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := s.repo.Business(ctx, workspaceID, today, monthStart, prevStart, prevEnd)
			if err == nil {
				o.Business = b
				o.RecentOrders, err = s.repo.RecentOrders(ctx, workspaceID, DashboardRecentOrders)
			}
			if err != nil {
				log.Printf("❌ dashboard sales (workspace %d): %v", workspaceID, err)
				o.MoneyFailed = true
			}
		}()
	}
	wg.Wait()
	if countsErr != nil {
		return Overview{}, countsErr
	}
	return o, nil
}
