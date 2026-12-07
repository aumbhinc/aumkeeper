package repository

import (
	"context"
	"fmt"
	"time"
)

// DashboardCounts are a workspace's headline numbers.
type DashboardCounts struct {
	Staff          int
	ActiveStaff    int
	Customers      int
	NewCustomers   int // created since the start of the month
	Members        int // people who can sign in to the workspace
	PendingInvites int
	Shifts         int // every shift ever clocked
	OpenTasks      int
	OverdueTasks   int // unfinished and due before today
}

// DashboardRepository reads the dashboard's counts in one round trip.
type DashboardRepository interface {
	Counts(ctx context.Context, workspaceID int, monthStart, now time.Time) (DashboardCounts, error)
}

type dashboardRepository struct {
	repos *Repositories
}

func NewDashboardRepository(r *Repositories) DashboardRepository {
	return &dashboardRepository{repos: r}
}

func (r *dashboardRepository) Counts(ctx context.Context, workspaceID int, monthStart, now time.Time) (DashboardCounts, error) {
	var c DashboardCounts
	err := r.repos.DB.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM staff WHERE workspace_id = $1),
			(SELECT count(*) FROM staff WHERE workspace_id = $1 AND status = 'active'),
			(SELECT count(*) FROM customers WHERE workspace_id = $1),
			(SELECT count(*) FROM customers WHERE workspace_id = $1 AND created_at >= $2),
			(SELECT count(*) FROM workspace_members WHERE workspace_id = $1),
			(SELECT count(*) FROM invitations
			  WHERE workspace_id = $1 AND accepted_at IS NULL AND expires_at > $3),
			(SELECT count(*) FROM time_entries t JOIN staff s ON s.id = t.staff_id
			  WHERE s.workspace_id = $1),
			(SELECT count(*) FROM tasks WHERE workspace_id = $1 AND status <> 'done'),
			(SELECT count(*) FROM tasks WHERE workspace_id = $1 AND status <> 'done'
			  AND due_date < $4::date)
	`, workspaceID, monthStart, now, now.Format("2006-01-02")).Scan(
		&c.Staff, &c.ActiveStaff, &c.Customers, &c.NewCustomers,
		&c.Members, &c.PendingInvites, &c.Shifts, &c.OpenTasks, &c.OverdueTasks,
	)
	if err != nil {
		return DashboardCounts{}, fmt.Errorf("dashboard counts: %w", err)
	}
	return c, nil
}
