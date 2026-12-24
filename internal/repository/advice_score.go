package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/advice"
	"aumkeeper/internal/config"
)

// AdviceScore is what became of the recommendations across the platform in
// the last 90 days, for AumKeeper staff (#1575). It holds counts only: no
// business, product, person or amount.
type AdviceScore struct {
	Businesses int // that answered at least one
	Kinds      []AdviceKindScore
	// After an approval, once four weeks have passed.
	Measured, Rose, Fell, Same int
	MeasuredBusinesses         int
	ApprovedBusinesses         int // with an approval that could be measured
	TooEarly, CantTell         int
	// Forecasts of the businesses above that had enough products.
	ForecastBusinesses, ForecastProducts, ForecastClose int
	Truncated                                           bool
}

// AdviceKindScore is one kind of recommendation's answers.
type AdviceKindScore struct {
	Kind                          string
	Approved, Rejected, Postponed int
	Businesses                    int
}

// MinScoreBusinesses is how many businesses must be behind a figure before
// staff see it, so that no figure is about one shop.
const MinScoreBusinesses = 5

// maxScoreBusinesses bounds the work of one page.
const maxScoreBusinesses = 200

// Score adds up answers and results. It is for platform staff only: the
// caller checks that.
func (r *AdviceRepository) Score(ctx context.Context, now time.Time) (AdviceScore, error) {
	var s AdviceScore
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := adviceQuery{tx: tx}
		if err := q.each(ctx, "answers by kind", `
			SELECT kind, COUNT(*) FILTER (WHERE status = 'approved')::int, COUNT(*) FILTER (WHERE status = 'rejected')::int,
			       COUNT(*) FILTER (WHERE status = 'postponed')::int, COUNT(DISTINCT workspace_id)::int
			FROM advice_decisions WHERE decided_at > $1::timestamptz - interval '90 days' AND decided_at <= $1 GROUP BY kind ORDER BY COUNT(*) DESC, kind`,
			func(rows pgx.Rows) error {
				var k AdviceKindScore
				if err := rows.Scan(&k.Kind, &k.Approved, &k.Rejected, &k.Postponed, &k.Businesses); err != nil {
					return err
				}
				s.Kinds = append(s.Kinds, k)
				return nil
			}, now); err != nil {
			return err
		}
		type shop struct {
			id   int
			zone string
		}
		var shops []shop
		if err := q.each(ctx, "answering businesses", `
			SELECT w.id, w.time_zone FROM workspaces w WHERE EXISTS (SELECT 1 FROM advice_decisions d
				WHERE d.workspace_id = w.id AND d.decided_at > $1::timestamptz - interval '90 days' AND d.decided_at <= $1) ORDER BY w.id`,
			func(rows pgx.Rows) error {
				var x shop
				if err := rows.Scan(&x.id, &x.zone); err != nil {
					return err
				}
				shops = append(shops, x)
				return nil
			}, now); err != nil {
			return err
		}
		s.Businesses = len(shops)
		if len(shops) > maxScoreBusinesses {
			shops, s.Truncated = shops[:maxScoreBusinesses], true
		}
		for _, x := range shops {
			loc := config.BusinessLocation(config.WithBusinessLocation(ctx, x.zone), config.Location())
			today := config.BusinessDate(now, loc)
			from := today.AddDate(0, 0, -advice.WindowDays)
			f := &advice.Facts{Today: today, From: from, To: today.AddDate(0, 0, -1)}
			wq := adviceQuery{tx: tx, ws: x.id, loc: loc, f: f, now: now, start: config.BusinessDayStart(from, loc), end: config.BusinessDayStart(today, loc)}
			ds, err := wq.decisions(ctx, today)
			if err != nil {
				return err
			}
			if err := wq.outcomes(ctx, ds, today); err != nil {
				return err
			}
			measured, seen := s.Measured, map[int]bool{}
			waiting := s.TooEarly + s.CantTell
			for _, d := range ds {
				// Stock and debts are a figure now, not a result over four
				// weeks, so only gross profit is counted.
				if d.Status != advice.Approved || d.Measure != advice.MeasureGross {
					continue
				}
				// Two approvals about one product have one result.
				early := !d.DecidedOn.AddDate(0, 0, advice.WindowDays).Before(today)
				if !early && seen[d.Ref] {
					continue
				}
				seen[d.Ref] = seen[d.Ref] || !early
				switch {
				case early:
					s.TooEarly++
				case !d.AfterKnown:
					s.CantTell++
				default:
					s.Measured++
					switch {
					case d.After > d.Baseline:
						s.Rose++
					case d.After < d.Baseline:
						s.Fell++
					default:
						s.Same++
					}
				}
			}
			if s.Measured > measured {
				s.MeasuredBusinesses++
			}
			if s.Measured+s.TooEarly+s.CantTell > measured+waiting {
				s.ApprovedBusinesses++
			}
			if err := wq.forecast(ctx); err != nil {
				return err
			}
			if f.Forecast.Known() {
				s.ForecastBusinesses++
				s.ForecastProducts += f.Forecast.Products
				s.ForecastClose += f.Forecast.Close
			}
		}
		return nil
	})
	if err != nil {
		return AdviceScore{}, fmt.Errorf("advice score: %w", err)
	}
	return s, nil
}
