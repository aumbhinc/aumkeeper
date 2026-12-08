package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// AdminRepository reads across every workspace, for AumKeeper's own team.
type AdminRepository interface {
	// Overview counts subscriptions, orders and feedback at now, the
	// sign-up funnel and new businesses per day (in tz) since since, and
	// lists the newest limit businesses.
	Overview(ctx context.Context, now, since time.Time, tz string, limit int) (domain.AdminOverview, error)
}

type adminRepository struct{ repos *Repositories }

func NewAdminRepository(r *Repositories) AdminRepository { return &adminRepository{repos: r} }

// signupPeople is everyone who asked for a sign-in link on their own:
// people who only joined another business by invitation are left out.
const signupPeople = `
	FROM users u
	WHERE u.created_at >= $1
	  AND NOT EXISTS (SELECT 1 FROM invitations i WHERE lower(i.email) = u.email)
	  AND NOT EXISTS (
	      SELECT 1 FROM workspace_members m JOIN workspaces w ON w.id = m.workspace_id
	      WHERE m.user_id = u.id AND w.created_by IS DISTINCT FROM u.id)`

func (r *adminRepository) Overview(ctx context.Context, now, since time.Time, tz string, limit int) (domain.AdminOverview, error) {
	db := r.repos.DB
	var o domain.AdminOverview

	err := db.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE s.status = 'trialing' AND s.trial_ends_at > $1),
		       count(*) FILTER (WHERE s.status = 'trialing' AND s.trial_ends_at <= $1),
		       count(*) FILTER (WHERE s.status = 'active' AND s.payment_method = 'card'),
		       count(*) FILTER (WHERE s.status = 'active' AND s.payment_method = 'in_person'),
		       count(*) FILTER (WHERE s.status = 'past_due'),
		       count(*) FILTER (WHERE s.status = 'canceled' OR s.status IS NULL),
		       (SELECT count(*) FROM plan_orders WHERE status = 'pending'),
		       (SELECT count(*) FROM feedback WHERE status = 'new')
		FROM workspaces w LEFT JOIN subscriptions s ON s.workspace_id = w.id`, now,
	).Scan(&o.Businesses, &o.Trialing, &o.TrialEnded, &o.PayingCard, &o.PayingInPerson,
		&o.PastDue, &o.Canceled, &o.OpenOrders, &o.NewFeedback)
	if err != nil {
		return o, fmt.Errorf("admin counts: %w", err)
	}

	// Monthly revenue from active plans, priced like the billing page.
	rows, err := db.Query(ctx, `SELECT plan, locations FROM subscriptions WHERE status = 'active'`)
	if err != nil {
		return o, fmt.Errorf("admin revenue: %w", err)
	}
	for rows.Next() {
		var plan string
		var locations int
		if err := rows.Scan(&plan, &locations); err != nil {
			rows.Close()
			return o, fmt.Errorf("admin revenue: %w", err)
		}
		if p, ok := domain.PlanByKey(plan); ok {
			o.MonthlyCents += p.MonthlyTotalCents(locations)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return o, fmt.Errorf("admin revenue: %w", err)
	}

	err = db.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE u.email_verified_at IS NOT NULL),
		       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM workspaces w WHERE w.created_by = u.id))
		`+signupPeople, since,
	).Scan(&o.Funnel.Requested, &o.Funnel.Verified, &o.Funnel.SetUp)
	if err != nil {
		return o, fmt.Errorf("admin funnel: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT (created_at AT TIME ZONE $2)::date, count(*)
		FROM workspaces WHERE created_at >= $1
		GROUP BY 1 ORDER BY 1`, since, tz)
	if err != nil {
		return o, fmt.Errorf("admin signups by day: %w", err)
	}
	for rows.Next() {
		var d domain.DayCount
		if err := rows.Scan(&d.Day, &d.Count); err != nil {
			rows.Close()
			return o, fmt.Errorf("admin signups by day: %w", err)
		}
		o.SignupsByDay = append(o.SignupsByDay, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return o, fmt.Errorf("admin signups by day: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT u.email, u.created_at, u.email_verified_at IS NOT NULL
		`+signupPeople+`
		  AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.created_by = u.id)
		ORDER BY u.created_at DESC, u.id DESC
		LIMIT 100`, since)
	if err != nil {
		return o, fmt.Errorf("admin stuck sign-ups: %w", err)
	}
	for rows.Next() {
		var s domain.AdminStuckUser
		if err := rows.Scan(&s.Email, &s.CreatedAt, &s.Verified); err != nil {
			rows.Close()
			return o, fmt.Errorf("admin stuck sign-ups: %w", err)
		}
		o.Stuck = append(o.Stuck, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return o, fmt.Errorf("admin stuck sign-ups: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT w.id, w.name, w.industry, w.team_size, w.state, COALESCE(u.email, ''), w.created_at,
		       COALESCE(s.status, 'canceled'), COALESCE(s.plan, ''), s.trial_ends_at,
		       COALESCE(s.locations, 1), COALESCE(s.payment_method, 'card'), s.paid_through,
		       (SELECT count(*) FROM workspace_members x WHERE x.workspace_id = w.id),
		       (SELECT count(*) FROM staff x WHERE x.workspace_id = w.id),
		       (SELECT count(*) FROM products x WHERE x.workspace_id = w.id),
		       (SELECT count(*) FROM customers x WHERE x.workspace_id = w.id),
		       (SELECT count(*) FROM orders x WHERE x.workspace_id = w.id),
		       (SELECT max(x.created_at) FROM orders x WHERE x.workspace_id = w.id)
		FROM workspaces w
		LEFT JOIN users u ON u.id = w.created_by
		LEFT JOIN subscriptions s ON s.workspace_id = w.id
		ORDER BY w.created_at DESC, w.id DESC
		LIMIT $1`, limit)
	if err != nil {
		return o, fmt.Errorf("admin businesses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var b domain.AdminBusiness
		var trialEnds *time.Time
		if err := rows.Scan(&b.ID, &b.Name, &b.Industry, &b.TeamSize, &b.State, &b.OwnerEmail, &b.CreatedAt,
			&b.Sub.Status, &b.Sub.Plan, &trialEnds, &b.Sub.Locations, &b.Sub.PaymentMethod, &b.Sub.PaidThrough,
			&b.Members, &b.Staff, &b.Products, &b.Customers, &b.Orders, &b.LastOrderAt); err != nil {
			return o, fmt.Errorf("admin businesses: %w", err)
		}
		if trialEnds != nil {
			b.Sub.TrialEndsAt = *trialEnds
		}
		o.Recent = append(o.Recent, b)
	}
	if err := rows.Err(); err != nil {
		return o, fmt.Errorf("admin businesses: %w", err)
	}
	return o, nil
}
