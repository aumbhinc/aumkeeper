package repository

import (
	"context"
	"testing"

	"aumkeeper/internal/advice"
)

func TestAdviceScoreCountsResultsNotEstimates(t *testing.T) {
	pool := advicePool(t)
	a, b := newAdviceShop(t, pool, "score-a@example.test"), newAdviceShop(t, pool, "score-b@example.test")
	decide := func(s *adviceShop, kind string, ref int, status, on, measure string, baseline int64) {
		s.exec(`INSERT INTO advice_decisions (workspace_id, kind, ref, title, status, decided_on, ask_again_on, worth_cents, urgency, measure, baseline_cents, decided_at)
			VALUES ($1, $2, $3, 'x', $4, $5::date, $5::date + 29, 999999999, 1, NULLIF($6, ''), CASE WHEN $6 = '' THEN NULL ELSE $7::bigint END, $5::date + interval '18 hours')`,
			s.ws, kind, ref, status, on, measure, baseline)
	}
	up, down := a.product("Up", "2.00", "1.20", 100, "2026-01-05 09:00"), a.product("Down", "2.00", "1.20", 100, "2026-01-05 09:00")
	for _, p := range []int{up, down} { // $8.00 gross each in the four weeks after 10 November
		a.sale("2026-11-20 12:00", p, 10, 1, "2.00", "0", "1.20")
	}
	a.sale("2026-10-20 12:00", down, 20, 1, "2.00", "0", "1.20")                            // $16.00 before, so it fell
	decide(a, "thin-margin", down, advice.Approved, "2026-11-11", advice.MeasureGross, 900) // one product, one result
	decide(a, "thin-margin", up, advice.Approved, "2026-11-10", advice.MeasureGross, 500)
	decide(a, "thin-margin", down, advice.Approved, "2026-11-10", advice.MeasureGross, 900)
	blank := b.product("Blank", "2.00", "0", 100, "2026-01-05 09:00")
	b.sale("2026-11-20 12:00", blank, 1, 1, "2.00", "0", "")
	decide(b, "thin-margin", blank, advice.Approved, "2026-11-10", advice.MeasureGross, 100)
	decide(b, "sold-out", blank, advice.Approved, "2026-12-20", advice.MeasureGross, 100)
	decide(b, "overdue", 1, advice.Approved, "2026-11-10", advice.MeasureOverdue, 100) // a figure now, not a result
	decide(b, "reorder", blank, advice.Rejected, "2026-12-01", "", 0)
	decide(b, "reorder", blank, advice.Postponed, "2026-08-01", "", 0) // over 90 days ago

	s, err := NewAdviceRepository(pool).Score(context.Background(), adviceNow)
	if err != nil {
		t.Fatal(err)
	}
	if s.Businesses != 2 || s.Measured != 2 || s.Rose != 1 || s.Fell != 1 || s.Same != 0 || s.MeasuredBusinesses != 1 || s.TooEarly != 1 || s.CantTell != 1 || s.ApprovedBusinesses != 2 {
		t.Errorf("%+v", s)
	}
	want := map[string]AdviceKindScore{
		"thin-margin": {"thin-margin", 4, 0, 0, 2}, "sold-out": {"sold-out", 1, 0, 0, 1},
		"overdue": {"overdue", 1, 0, 0, 1}, "reorder": {"reorder", 0, 1, 0, 1}}
	if len(s.Kinds) != len(want) {
		t.Errorf("%+v", s.Kinds)
	}
	for _, k := range s.Kinds {
		if k != want[k.Kind] {
			t.Errorf("%+v, want %+v", k, want[k.Kind])
		}
	}
}
