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
// was answered, or it was answered already.
var ErrAdviceGone = errors.New("advice: recommendation is no longer current")

// Decide records an owner's answer to a recommendation. The recommendation
// is worked out again from the records: nothing but its kind and record id
// comes from the form. Ownership is checked again in the write itself. The
// same answer twice in a day is recorded once.
func (r *AdviceRepository) Decide(ctx context.Context, ws, userID int, now time.Time, kind string, ref int, status string) error {
	days, ok := advice.AskAgainDays[status]
	if !ok {
		return fmt.Errorf("advice: invalid answer %q", status)
	}
	f, err := r.Facts(ctx, ws, userID, now)
	if err != nil {
		return err
	}
	var item *advice.Item
	for _, it := range advice.Recommend(f) {
		if it.Kind == kind && it.Ref == ref {
			item = &it
			break
		}
	}
	if item == nil {
		return ErrAdviceGone
	}
	var measure *string
	var baseline *int64
	if m, c, ok := advice.Baseline(f, *item); ok {
		measure, baseline = &m, &c
	}
	title := []rune(item.Title)
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO advice_decisions (workspace_id, kind, ref, title, status, decided_on, ask_again_on, worth_cents, measure, baseline_cents, decided_by)
		SELECT $1, $3, $4, $5, $6, $7::date, $8::date, $9, $10, $11, $2
		FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'
		ON CONFLICT (workspace_id, kind, ref, decided_on) DO NOTHING`,
		ws, userID, item.Kind, item.Ref, string(title[:min(len(title), 500)]), status, isoDay(f.Today), isoDay(f.Today.AddDate(0, 0, days)),
		item.BenefitCents, measure, baseline)
	if err != nil {
		return fmt.Errorf("advice decision: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var same bool
	if err := r.pool.QueryRow(ctx, `SELECT status = $5 FROM advice_decisions
		WHERE workspace_id = $1 AND kind = $2 AND ref = $3 AND decided_on = $4::date`, ws, kind, ref, isoDay(f.Today), status).Scan(&same); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("advice decision: %w", err)
	}
	if !same {
		return ErrAdviceGone
	}
	return nil
}

// Decisions lists the newest answers of the last 90 days, one for each
// recommendation, with the figure since for those that were approved.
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
			// The four whole weeks after the day of the decision.
			from, to := d.DecidedOn.AddDate(0, 0, 1), d.DecidedOn.AddDate(0, 0, advice.WindowDays)
			if !to.Before(today) {
				continue
			}
			err = q.tx.QueryRow(ctx, saleLines+` SELECT COALESCE(SUM(net_cents), 0)::bigint - COALESCE(ROUND(SUM(cost_cents)), 0)::bigint,
				COUNT(*) FILTER (WHERE cost_cents IS NULL) = 0 FROM ev WHERE product_id = $4`,
				q.ws, isoDay(from), isoDay(to), d.Ref).Scan(&d.After, &d.AfterKnown)
		case advice.MeasureStock:
			err = q.tx.QueryRow(ctx, `SELECT COALESCE(SUM(stock_quantity * cost * 100), 0)::bigint, COALESCE(BOOL_AND(cost > 0), false)
				FROM products WHERE workspace_id = $1 AND id = $2`, q.ws, d.Ref).Scan(&d.After, &d.AfterKnown)
		case advice.MeasureOverdue:
			d.AfterKnown = true
			err = q.tx.QueryRow(ctx, `SELECT COALESCE(SUM(i.amount - i.amount_paid) * 100, 0)::bigint
				FROM invoices i JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
				WHERE i.workspace_id = $1 AND o.customer_id = $2 AND i.status = 'unpaid' AND i.due_date < $3::date`, q.ws, d.Ref, isoDay(today)).Scan(&d.After)
		}
		if err != nil {
			return fmt.Errorf("advice outcome: %w", err)
		}
	}
	return nil
}

// decisions reads the newest answer to each recommendation of the last 90 days.
func (q adviceQuery) decisions(ctx context.Context, today time.Time) ([]advice.Decision, error) {
	var out []advice.Decision
	err := q.each(ctx, "decisions", `
		SELECT * FROM (
			SELECT DISTINCT ON (kind, ref) kind, ref, title, status, decided_on, ask_again_on, worth_cents,
			       COALESCE(measure, ''), COALESCE(baseline_cents, 0)
			FROM advice_decisions WHERE workspace_id = $1 AND decided_on > $2::date - 90
			ORDER BY kind, ref, decided_on DESC
		) d ORDER BY decided_on DESC, kind, ref LIMIT 500`,
		func(rows pgx.Rows) error {
			var d advice.Decision
			if err := rows.Scan(&d.Kind, &d.Ref, &d.Title, &d.Status, &d.DecidedOn, &d.AskAgain, &d.WorthCents, &d.Measure, &d.Baseline); err != nil {
				return err
			}
			out = append(out, d)
			return nil
		}, q.ws, isoDay(today))
	return out, err
}
