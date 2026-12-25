package repository

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/advice"
)

// Ordinary records that once hid something from the owner, or showed a
// change where there was none (third review of #1564).
func TestAdviceAnswersHideNothingNew(t *testing.T) {
	pool := advicePool(t)
	ctx := context.Background()
	repo := NewAdviceRepository(pool)
	list := func(s *adviceShop, now time.Time) []advice.Item {
		s.t.Helper()
		ds, err := repo.Decisions(ctx, s.ws, s.owner, now)
		if err != nil {
			s.t.Fatal(err)
		}
		f := s.facts(now)
		return advice.Open(advice.Recommend(f), ds, f.Today, f.Scale)
	}
	kind := func(items []advice.Item, k string) (out []advice.Item) {
		for _, it := range items {
			if it.Kind == k {
				out = append(out, it)
			}
		}
		return out
	}
	answer := func(s *adviceShop, now time.Time, it advice.Item, status string) {
		s.t.Helper()
		if err := repo.Decide(ctx, s.ws, s.owner, now, Answer{Kind: it.Kind, Period: it.Period, Ref: it.Ref, Status: status, Urgency: it.Urgency, WorthCents: it.BenefitCents, Size: it.Size}); err != nil {
			s.t.Fatalf("%s: %v", it.Kind, err)
		}
	}
	outcome := func(s *adviceShop, now time.Time) advice.Decision {
		s.t.Helper()
		ds, err := repo.Decisions(ctx, s.ws, s.owner, now)
		if err != nil || len(ds) == 0 {
			s.t.Fatal(ds, err)
		}
		return ds[0]
	}
	day := func(from time.Time, n int) string { return from.AddDate(0, 0, n).Format(time.DateOnly) + " 12:00" }
	money := func(c int64) string { return fmt.Sprintf("$%d.%02d", c/100, c%100) }

	t.Run("sold out again after a delivery", func(t *testing.T) {
		s := newAdviceShop(t, pool, "again@example.test")
		p := s.product("Cola", "2.00", "1.20", 0, "2026-01-05 09:00")
		s.countedEmpty(p)
		for d := -30; d <= 15; d++ {
			s.sale(day(adviceNow, d), p, 5, 1, "2.00", "0", "1.20")
		}
		first := kind(list(s, adviceNow), "sold-out")
		if len(first) != 1 {
			t.Fatal("not sold out")
		}
		answer(s, adviceNow, first[0], advice.Approved)
		if len(kind(list(s, adviceNow.AddDate(0, 0, 3)), "sold-out")) != 0 {
			t.Error("asked again though nothing was delivered")
		}
		s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at) VALUES ($1, $2, 70, 70, 'received', $3)`, s.ws, p, adviceNow.AddDate(0, 0, 1))
		if len(kind(list(s, adviceNow.AddDate(0, 0, 16)), "sold-out")) != 1 {
			t.Error("a new shortage after the delivery stayed hidden")
		}
	})

	t.Run("the fourth and fifth debtor", func(t *testing.T) {
		s := newAdviceShop(t, pool, "five@example.test")
		p := s.product("Desk", "1000.00", "600.00", 50, "2026-01-05 09:00")
		for n := 1; n <= 5; n++ {
			o, _ := s.sale("2026-10-01 12:00", p, 1, 1, "1000.00", "0", "600.00")
			c := s.id(`INSERT INTO customers (workspace_id, first_name, last_name, company) VALUES ($1, 'C', $2, '') RETURNING id`, s.ws, fmt.Sprint(n))
			s.exec(`UPDATE orders SET customer_id = $2 WHERE id = $1`, o, c)
			s.exec(`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount) VALUES ($1, $2, $3, '2026-10-01', '2026-11-01', $4)`, s.ws, n, o, 1000+n)
		}
		first := kind(list(s, adviceNow), "overdue")
		if len(first) != 3 {
			t.Fatalf("%d shown, want 3", len(first))
		}
		for _, it := range first {
			answer(s, adviceNow, it, advice.Rejected)
		}
		if rest := kind(list(s, adviceNow), "overdue"); len(rest) != 2 {
			t.Errorf("%d left, want the 2 never shown", len(rest))
		}
	})

	t.Run("many more returns", func(t *testing.T) {
		s := newAdviceShop(t, pool, "returns@example.test")
		p := s.product("Lamp", "20.00", "8.00", 100, "2026-01-05 09:00")
		o, item := s.sale("2026-12-10 12:00", p, 30, 1, "20.00", "0", "8.00")
		s.refund("2026-12-12 12:00", o, item, 3, 6000, 2400)
		first := kind(list(s, adviceNow), "many-returns")
		if len(first) != 1 {
			t.Fatal("three returns of thirty not noticed")
		}
		answer(s, adviceNow, first[0], advice.Rejected)
		s.refund("2026-12-20 12:00", o, item, 1, 2000, 800)
		if len(kind(list(s, adviceNow), "many-returns")) != 0 {
			t.Error("asked again for one more return")
		}
		s.refund("2026-12-21 12:00", o, item, 20, 40000, 16000)
		if len(kind(list(s, adviceNow), "many-returns")) != 1 {
			t.Error("24 returns of 30 stayed hidden")
		}
	})

	t.Run("a product two weeks old has no before", func(t *testing.T) {
		s := newAdviceShop(t, pool, "young@example.test")
		p := s.product("Mug", "3.00", "1.00", 0, day(adviceNow, -14))
		s.countedEmpty(p)
		for d := -14; d <= 29; d++ {
			s.sale(day(adviceNow, d), p, 5, 1, "3.00", "0", "1.00")
		}
		first := kind(list(s, adviceNow), "sold-out")
		if len(first) != 1 {
			t.Fatal("not sold out")
		}
		answer(s, adviceNow, first[0], advice.Approved)
		d := outcome(s, adviceNow.AddDate(0, 0, 29))
		if d.AfterKnown || !d.TooNew || !strings.Contains(d.Outcome(adviceNow.AddDate(0, 0, 29), money), "less than four weeks") {
			t.Errorf("%+v", d)
		}
	})

	t.Run("orders handed over after the answer count before it", func(t *testing.T) {
		s := newAdviceShop(t, pool, "cakes@example.test")
		p := s.product("Cake", "30.00", "10.00", 0, "2026-01-05 09:00")
		s.countedEmpty(p)
		var open []int
		for d := -28; d <= 28; d++ {
			o, _ := s.sale(day(adviceNow, d), p, 1, 1, "30.00", "0", "10.00")
			if d < 0 && d >= -10 {
				open = append(open, o)
			}
		}
		s.exec(`UPDATE orders SET status = 'open' WHERE id = ANY($1)`, open)
		first := kind(list(s, adviceNow), "sold-out")
		if len(first) != 1 {
			t.Fatal("not sold out")
		}
		answer(s, adviceNow, first[0], advice.Approved)
		s.exec(`UPDATE orders SET status = 'fulfilled' WHERE id = ANY($1)`, open)
		if d := outcome(s, adviceNow.AddDate(0, 0, 29)); !d.AfterKnown || d.Baseline != 56000 || d.After != 56000 {
			t.Errorf("a steady cake a day: before %d, after %d, %+v", d.Baseline, d.After, d)
		}
	})

	t.Run("no result is promised without a cost", func(t *testing.T) {
		s := newAdviceShop(t, pool, "nocost@example.test")
		p := s.product("Soap", "4.00", "0", 20, "2026-01-05 09:00")
		s.sale("2026-12-10 12:00", p, 10, 1, "4.00", "0", "")
		first := kind(list(s, adviceNow), "missing-cost")
		if len(first) != 1 {
			t.Fatal("missing cost not noticed")
		}
		answer(s, adviceNow, first[0], advice.Approved)
		d := outcome(s, adviceNow)
		if got := d.Outcome(d.DecidedOn, money); d.Measure != "" || !strings.HasPrefix(got, "No result is shown") {
			t.Errorf("%q, %+v", got, d)
		}
	})
}
