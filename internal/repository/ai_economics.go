package repository

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/domain"
)

// aiCounted is what an ai_spend_events row costs in the report, as the caps
// count it (internal/aispend): the settled cost, or a reservation made in
// the last 15 minutes; released calls cost nothing.
const aiCounted = `CASE WHEN e.status = 'settled' THEN e.cost_millicents
	WHEN e.status = 'reserved' AND e.created_at > $1::timestamptz - INTERVAL '15 minutes' THEN e.reserved_millicents
	ELSE 0 END`

// AIEconomics reports the UTC month containing now: AI spending per
// business, workflow and model, set against plan revenue (#1093). It only
// reads.
func (r *adminRepository) AIEconomics(ctx context.Context, now time.Time) (domain.AIEconomics, error) {
	db := r.repos.DB
	u := now.UTC()
	e := domain.AIEconomics{MonthStart: time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)}
	const events = `FROM ai_spend_events e WHERE e.status <> 'released' AND e.created_at >= $2 AND e.created_at <= $1`

	// Plan revenue per business, priced as the admin overview prices it.
	revenue := `
		WITH rev AS (
			SELECT s.workspace_id, s.plan,
			       ROUND(s.unit_price_cents::numeric
			             * CASE WHEN s.plan = 'specialist' THEN s.locations ELSE 1 END
			             * CASE WHEN s.billing_interval = 'week' THEN 52.0 / 12 ELSE 1 END)::bigint AS monthly
			FROM subscriptions s
			WHERE s.plan IN ('standard', 'intelligent', 'specialist')
			  AND ` + effectiveStatus("s", "$1::timestamptz") + ` = 'active')`

	if err := db.QueryRow(ctx, revenue+`
		SELECT COALESCE(SUM(monthly), 0)::bigint, count(*) FROM rev WHERE monthly > 0`, now,
	).Scan(&e.RevenueCents, &e.PayingBusinesses); err != nil {
		return e, fmt.Errorf("ai economics revenue: %w", err)
	}

	rows, err := db.Query(ctx, revenue+`
		SELECT w.id, w.name, COALESCE(rev.plan, ''), x.calls, x.cost, COALESCE(rev.monthly, 0)
		FROM (SELECT e.workspace_id, count(*) AS calls, COALESCE(SUM(`+aiCounted+`), 0)::bigint AS cost
		      `+events+` AND e.workspace_id IS NOT NULL GROUP BY e.workspace_id) x
		JOIN workspaces w ON w.id = x.workspace_id
		LEFT JOIN rev ON rev.workspace_id = x.workspace_id AND rev.monthly > 0
		ORDER BY x.cost DESC, w.id`, now, e.MonthStart)
	if err != nil {
		return e, fmt.Errorf("ai economics businesses: %w", err)
	}
	for rows.Next() {
		var b domain.AIBusinessCost
		if err := rows.Scan(&b.WorkspaceID, &b.Name, &b.Plan, &b.Calls, &b.Millicents, &b.RevenueCents); err != nil {
			rows.Close()
			return e, err
		}
		if b.RevenueCents == 0 {
			b.Plan = ""
		}
		e.Businesses = append(e.Businesses, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return e, err
	}

	if err := db.QueryRow(ctx, `SELECT count(*), COALESCE(SUM(`+aiCounted+`), 0)::bigint `+events+` AND e.workspace_id IS NULL`,
		now, e.MonthStart).Scan(&e.PublicCalls, &e.PublicMillicents); err != nil {
		return e, fmt.Errorf("ai economics public helper: %w", err)
	}

	// A repeat is a call within the window of the previous call by the same
	// business (or the website helper, workspace 0) for the same workflow.
	rows, err = db.Query(ctx, `
		SELECT feature, count(*), COALESCE(SUM(cost), 0)::bigint,
		       count(*) FILTER (WHERE created_at - prev <= make_interval(secs => $3))
		FROM (SELECT e.feature, e.created_at, `+aiCounted+` AS cost,
		             lag(e.created_at) OVER (PARTITION BY COALESCE(e.workspace_id, 0), e.feature ORDER BY e.created_at, e.id) AS prev
		      `+events+`) x
		GROUP BY feature ORDER BY 3 DESC, feature`, now, e.MonthStart, domain.AIRepeatWindow.Seconds())
	if err != nil {
		return e, fmt.Errorf("ai economics features: %w", err)
	}
	for rows.Next() {
		var f domain.AIFeatureCost
		if err := rows.Scan(&f.Feature, &f.Calls, &f.Millicents, &f.Repeats); err != nil {
			rows.Close()
			return e, err
		}
		e.Features = append(e.Features, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return e, err
	}

	rows, err = db.Query(ctx, `SELECT e.model, count(*), COALESCE(SUM(`+aiCounted+`), 0)::bigint `+events+`
		GROUP BY e.model ORDER BY 3 DESC, e.model`, now, e.MonthStart)
	if err != nil {
		return e, fmt.Errorf("ai economics models: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m domain.AIModelCost
		if err := rows.Scan(&m.Model, &m.Calls, &m.Millicents); err != nil {
			return e, err
		}
		e.Models = append(e.Models, m)
	}
	return e, rows.Err()
}
