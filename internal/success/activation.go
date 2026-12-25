package success

// How long each business took from registration to its first product, to
// going online and to its first paid sale (#1671). Every time is read from
// the business's own records; one that was never recorded stays unknown.

import (
	"context"
	"fmt"
	"time"

	"aumkeeper/internal/repository"
)

// Target is the founder's time from registration to a first paid sale.
const Target = 5 * time.Minute

// Weeks is how many registration weeks the summary covers.
const Weeks = 12

// preparedByStaffSQL is true for a business (workspaces w) that our team
// prepared and its owner claimed later: it was created before the owner
// registered, so no time can be counted from its creation.
const preparedByStaffSQL = `EXISTS (SELECT 1 FROM ownership_claims oc WHERE oc.workspace_id = w.id AND oc.accepted_at IS NOT NULL)`

const firstProductSQL = `(SELECT min(p.created_at) FROM products p WHERE p.workspace_id = w.id)`

// wentOnlineSQL is when the business (workspaces w) first went online, given
// the parameter holding repository.WentOnlineTrackedFrom. An older business
// may have been online long before its event was written (the Go online steps
// still write one, for /admin/growth), so its event is not that time.
func wentOnlineSQL(trackedFrom string) string {
	return `(SELECT g.occurred_at FROM growth_conversion_events g
		WHERE g.workspace_id = w.id AND g.event_type = 'went_online'
		  AND w.created_at >= ` + trackedFrom + `::timestamptz)`
}

// paidSaleJoin adds ps for workspaces w: whether it has a paid sale
// (ps.has), and the time of the first one (ps.first_at, NULL when that was
// never recorded).
//
// A sale is a fulfilled order, as /executive counts it, here with money
// paid on an invoice that isn't void, and not all given back by refunds or
// voids. It became a paid sale when it was both handed over and paid. An
// online order is handed over in the pickup queue. A counter order paid as
// it was rung up was handed over then; one paid later has only updated_at,
// which a customer merge overwrites.
const paidSaleJoin = `
	LEFT JOIN LATERAL (
		SELECT count(*) > 0 AS has,
		       -- A sale of unknown time that may be the earliest hides the rest.
		       CASE WHEN min(x.created_at) FILTER (WHERE x.paid_at IS NULL) < min(x.paid_at) THEN NULL
		            ELSE min(x.paid_at) END AS first_at
		FROM (
			SELECT o.created_at,
			       CASE
			       WHEN pay.first_at IS NULL THEN NULL
			       WHEN o.channel = 'counter' AND pay.first_at = o.created_at THEN o.created_at
			       WHEN o.channel = 'counter' THEN
			           CASE WHEN NOT EXISTS (SELECT 1 FROM customer_merges m
			                    WHERE m.workspace_id = o.workspace_id AND m.merged_at = o.updated_at)
			                THEN GREATEST(o.updated_at, pay.first_at) END
			       ELSE (SELECT CASE WHEN pw.collected_at IS NOT NULL THEN GREATEST(pw.collected_at, pay.first_at) END
			             FROM pickup_workflows pw WHERE pw.order_id = o.id)
			       END AS paid_at
			FROM orders o
			CROSS JOIN LATERAL (
				-- Payments copied from older paid invoices have no real time.
				SELECT count(*) AS n, min(p.created_at) FILTER (WHERE p.note <> 'Recorded before part payments') AS first_at
				FROM invoices i JOIN invoice_payments p ON p.invoice_id = i.id AND p.workspace_id = i.workspace_id
				WHERE i.order_id = o.id AND i.workspace_id = o.workspace_id AND i.status <> 'void'
			) pay
			WHERE o.workspace_id = w.id AND o.status = 'fulfilled' AND pay.n > 0
			  AND NOT (o.total > 0 AND o.total * 100 <= COALESCE(
			      (SELECT sum(r.net_cents + r.tax_cents) FROM sale_reversals r WHERE r.order_id = o.id), 0))
		) x
	) ps ON true`

// Week is the businesses registered in one week (Monday, UTC) and how far
// and how fast they got. A step can be reached without a recorded time, so
// each median says how many businesses it is taken over.
type Week struct {
	Start      time.Time
	Registered int
	Product    Step
	Online     Step
	PaidSale   Step
	// WithinTarget made a first paid sale within Target of registering.
	WithinTarget int
}

// Step is one activation step of a week's businesses.
type Step struct {
	Reached int
	Timed   int           // of Reached, how many have a recorded time
	Median  time.Duration // over the Timed; meaningless when Timed is 0
}

// Weekly summarizes the businesses registered in the Weeks weeks ending with
// now's, newest first, leaving out weeks with none. Businesses our team
// prepared are not registrations, claimed or not.
func Weekly(ctx context.Context, db DB, now time.Time) ([]Week, error) {
	u := now.UTC()
	monday := time.Date(u.Year(), u.Month(), u.Day()-(int(u.Weekday())+6)%7, 0, 0, 0, 0, time.UTC)
	since := monday.AddDate(0, 0, -7*(Weeks-1))
	rows, err := db.Query(ctx, `
		WITH a AS (
			SELECT date_trunc('week', w.created_at AT TIME ZONE 'UTC')::date AS wk,
			       -- A time before registration (imported or prepared data)
			       -- is no duration: the step counts, untimed.
			       f.product_at IS NOT NULL AS product,
			       CASE WHEN f.product_at >= w.created_at THEN EXTRACT(EPOCH FROM f.product_at - w.created_at)::float8 END AS product_s,
			       -- Online now, or an online order, shows it went online
			       -- even where the time was never recorded.
			       f.online_at IS NOT NULL
			         OR EXISTS (SELECT 1 FROM orders o WHERE o.workspace_id = w.id AND o.channel <> 'counter' AND o.status <> 'cancelled')
			         OR EXISTS (SELECT 1 FROM storefronts s JOIN products p ON p.workspace_id = s.workspace_id
			             WHERE s.workspace_id = w.id AND s.enabled AND p.online_published AND p.status = 'active'
			               AND p.online_price IS NOT NULL AND p.min_age IS NULL) AS online,
			       CASE WHEN f.online_at >= w.created_at THEN EXTRACT(EPOCH FROM f.online_at - w.created_at)::float8 END AS online_s,
			       ps.has AS sold,
			       CASE WHEN ps.first_at >= w.created_at THEN EXTRACT(EPOCH FROM ps.first_at - w.created_at)::float8 END AS sale_s
			FROM workspaces w
			CROSS JOIN LATERAL (SELECT `+firstProductSQL+` AS product_at, `+wentOnlineSQL("$4")+` AS online_at) f
			`+paidSaleJoin+`
			WHERE w.created_at >= $1 AND w.created_at <= $2 AND NOT w.unclaimed AND NOT `+preparedByStaffSQL+`)
		SELECT wk, count(*),
		       count(*) FILTER (WHERE product), count(product_s), COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY product_s), 0),
		       count(*) FILTER (WHERE online), count(online_s), COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY online_s), 0),
		       count(*) FILTER (WHERE sold), count(sale_s), COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY sale_s), 0),
		       count(*) FILTER (WHERE sale_s <= $3)
		FROM a GROUP BY wk ORDER BY wk DESC`, since, now, Target.Seconds(), repository.WentOnlineTrackedFrom)
	if err != nil {
		return nil, fmt.Errorf("success: weekly: %w", err)
	}
	defer rows.Close()
	var out []Week
	for rows.Next() {
		var w Week
		var product, online, sale float64
		if err := rows.Scan(&w.Start, &w.Registered, &w.Product.Reached, &w.Product.Timed, &product,
			&w.Online.Reached, &w.Online.Timed, &online,
			&w.PaidSale.Reached, &w.PaidSale.Timed, &sale, &w.WithinTarget); err != nil {
			return nil, fmt.Errorf("success: weekly: %w", err)
		}
		seconds := func(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
		w.Product.Median, w.Online.Median, w.PaidSale.Median = seconds(product), seconds(online), seconds(sale)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("success: weekly: %w", err)
	}
	return out, nil
}

// Took is how long a step took: "under 1 min", "4 min", "2 h 10 min",
// "3 days".
func Took(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under 1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		if m := int(d.Minutes()) % 60; m > 0 {
			return fmt.Sprintf("%d h %d min", int(d.Hours()), m)
		}
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// Times says how long the business took to each step, for the page: a
// duration, "not yet" for a step not reached, or "not recorded".
func (s Signals) Times() (product, online, sale string) {
	took := func(at *time.Time, reached bool) string {
		switch {
		// A time before registration (imported or prepared data) is no
		// duration.
		case at != nil && !at.Before(s.CreatedAt):
			return Took(at.Sub(s.CreatedAt))
		case reached || at != nil:
			return "not recorded"
		}
		return "not yet"
	}
	return took(s.FirstProductAt, false),
		took(s.WentOnlineAt, s.OnlineNow() || s.FirstOnlineAt != nil),
		took(s.FirstPaidSaleAt, s.HasPaidSale())
}

// OnlineNow reports whether customers can see a product now.
func (s Signals) OnlineNow() bool { return s.StoreEnabled && s.PublishedCount > 0 }

// HasPaidSale reports a paid sale, whether or not its time is known.
func (s Signals) HasPaidSale() bool { return s.FirstPaidSaleAt != nil || s.PaidSaleUntimed }
