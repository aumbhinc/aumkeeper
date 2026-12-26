package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/advice"
	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
)

// ErrAdviceGone means the records no longer support the recommendation that
// was answered, it is now a more serious one than the owner saw, or it is
// already answered.
var ErrAdviceGone = errors.New("advice: recommendation is no longer current")

// Answer is what an owner's form says. Urgency, WorthCents and Size are what the
// page showed: an answer to a small matter is never taken for an answer to
// the large one it has become.
type Answer struct {
	Kind, Period, Status string
	Ref                  int
	Urgency              advice.Urgency
	WorthCents, Size     int64
}

// Decide records an owner's answer to a recommendation. The recommendation
// is worked out again from the records, and the owner's role is checked
// again in the write. The same answer sent twice is recorded once.
func (r *AdviceRepository) Decide(ctx context.Context, ws, userID int, now time.Time, a Answer) error {
	days, ok := advice.AskAgainDays[a.Status]
	if !ok {
		return fmt.Errorf("advice: invalid answer %q", a.Status)
	}
	f, err := r.Facts(ctx, ws, userID, now)
	if err != nil {
		return err
	}
	var item *advice.Item
	for _, it := range advice.Recommend(f) {
		if it.Kind == a.Kind && it.Ref == a.Ref && it.Period == a.Period {
			item = &it
			break
		}
	}
	if item == nil || advice.Worse(*item, a.Urgency, a.WorthCents, a.Size, f.Scale) {
		return ErrAdviceGone
	}
	var measure *string
	var baseline *int64
	if m, c, ok := advice.Baseline(f, *item); ok {
		measure, baseline = &m, &c
	}
	title := []rune(item.Title)
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		// One answer at a time for a business, so that a double tap finds
		// the first one.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1472, $1)`, ws); err != nil {
			return fmt.Errorf("advice decision: %w", err)
		}
		q := adviceQuery{tx: tx, ws: ws}
		ds, err := q.decisions(ctx, f.Today)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if !d.Same(*item) {
				continue
			}
			if d.Hides(*item, f.Today, f.Scale) {
				if d.Status == a.Status && d.DecidedOn.Equal(f.Today) {
					return nil // the same tap again
				}
				return ErrAdviceGone
			}
			break
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO advice_decisions (workspace_id, kind, ref, period, title, status, decided_on, ask_again_on, worth_cents, urgency, measure, baseline_cents, size, decided_at, decided_by)
			SELECT $1, $3, $4, $5, $6, $7, $8::date, $9::date, $10, $11, $12, $13, $14, $15, $2
			FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'`,
			ws, userID, item.Kind, item.Ref, item.Period, string(title[:min(len(title), 500)]), a.Status,
			isoDay(f.Today), isoDay(f.Today.AddDate(0, 0, days)), item.BenefitCents, int(item.Urgency), measure, baseline, item.Size, now)
		if err != nil {
			return fmt.Errorf("advice decision: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrAdviceOwner
		}
		return nil
	})
}

// Decisions lists the answers of the last 90 days, newest first, with the
// figure since for those that were approved.
func (r *AdviceRepository) Decisions(ctx context.Context, ws, userID int, now time.Time) ([]advice.Decision, error) {
	var out []advice.Decision
	err := r.snapshot(ctx, ws, userID, func(tx pgx.Tx, loc *time.Location, _ currency.Currency) error {
		today := config.BusinessDate(now, loc)
		q := adviceQuery{tx: tx, ws: ws, loc: loc}
		var err error
		if out, err = q.decisions(ctx, today); err != nil {
			return err
		}
		return q.outcomes(ctx, out, today)
	})
	return out, err
}

// outcomes fills in the figure since for each approved answer in ds.
func (q adviceQuery) outcomes(ctx context.Context, ds []advice.Decision, today time.Time) error {
	for i := range ds {
		d := &ds[i]
		if d.Status != advice.Approved {
			continue
		}
		var err error
		switch d.Measure {
		case advice.MeasureGross:
			// The four whole weeks before the day of the decision and the
			// four after it, both from the records as they are now.
			from, to := d.DecidedOn.AddDate(0, 0, -advice.WindowDays), d.DecidedOn.AddDate(0, 0, advice.WindowDays)
			var added time.Time
			err = q.tx.QueryRow(ctx, `SELECT created_at FROM products WHERE workspace_id = $1 AND id = $2`, q.ws, d.Ref).Scan(&added)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("advice outcome: %w", err)
			}
			d.TooNew = config.BusinessDate(added, q.loc).After(from)
			if d.TooNew || !to.Before(today) {
				continue
			}
			err = q.tx.QueryRow(ctx, saleLines+` SELECT
				COALESCE(SUM(net_cents) FILTER (WHERE d < $5::date), 0)::bigint - COALESCE(ROUND(SUM(cost_cents) FILTER (WHERE d < $5::date)), 0)::bigint,
				COALESCE(SUM(net_cents) FILTER (WHERE d > $5::date), 0)::bigint - COALESCE(ROUND(SUM(cost_cents) FILTER (WHERE d > $5::date)), 0)::bigint,
				COUNT(*) FILTER (WHERE cost_cents IS NULL AND d <> $5::date) = 0 FROM ev WHERE product_id = $4`,
				q.ws, isoDay(from), isoDay(to), d.Ref, isoDay(d.DecidedOn)).Scan(&d.Baseline, &d.After, &d.AfterKnown)
		case advice.MeasureStock:
			err = q.tx.QueryRow(ctx, `SELECT COALESCE(SUM(stock_quantity * cost * 100), 0)::bigint, COALESCE(BOOL_AND(cost > 0), false)
				FROM products WHERE workspace_id = $1 AND id = $2`, q.ws, d.Ref).Scan(&d.After, &d.AfterKnown)
		case advice.MeasureOverdue:
			// A customer merged into another since is that customer now.
			err = q.tx.QueryRow(ctx, `
				WITH RECURSIVE who AS (
					SELECT $2::bigint AS id
					UNION SELECT m.kept_customer_id FROM customer_merges m JOIN who ON m.workspace_id = $1 AND m.merged_customer_id = who.id
				)
				SELECT COALESCE((SELECT SUM(i.amount - i.amount_paid) * 100
				                 FROM invoices i JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
				                 WHERE i.workspace_id = $1 AND o.customer_id IN (SELECT id FROM who) AND i.status = 'unpaid' AND i.due_date < $3::date), 0)::bigint,
				       EXISTS (SELECT 1 FROM customers WHERE workspace_id = $1 AND id IN (SELECT id FROM who)),
				       (SELECT COUNT(*) FROM who) > 1`,
				q.ws, d.Ref, isoDay(today)).Scan(&d.After, &d.AfterKnown, &d.Merged)
		}
		if err != nil {
			return fmt.Errorf("advice outcome: %w", err)
		}
	}
	return nil
}

// decisions reads the answers of the last 90 days, newest first.
func (q adviceQuery) decisions(ctx context.Context, today time.Time) ([]advice.Decision, error) {
	var out []advice.Decision
	err := q.each(ctx, "decisions", `
		SELECT kind, ref, period, title, status, decided_on, ask_again_on, worth_cents, urgency, COALESCE(measure, ''), COALESCE(baseline_cents, 0), size, decided_at
		FROM advice_decisions WHERE workspace_id = $1 AND decided_on > $2::date - 90
		ORDER BY decided_on DESC, id DESC LIMIT 1000`,
		func(rows pgx.Rows) error {
			var d advice.Decision
			if err := rows.Scan(&d.Kind, &d.Ref, &d.Period, &d.Title, &d.Status, &d.DecidedOn, &d.AskAgain, &d.WorthCents, &d.Urgency, &d.Measure, &d.Baseline, &d.Size, &d.DecidedAt); err != nil {
				return err
			}
			out = append(out, d)
			return nil
		}, q.ws, isoDay(today))
	return out, err
}
