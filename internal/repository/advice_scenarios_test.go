package repository

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/advice"
)

// TestAdviceScenarios runs whole businesses with a known truth through the
// recommendations (#1573): what must be said about each is listed exactly,
// so anything invented fails as much as anything missed.
func TestAdviceScenarios(t *testing.T) {
	pool := advicePool(t)
	const retail, restaurant, service = "Retail", "Restaurant & food service", "Beauty & wellness"
	day := func(ago int, clock string) string {
		return time.Date(2026, 12, 23-ago, 0, 0, 0, 0, time.UTC).Format(time.DateOnly) + " " + clock
	}
	type shop struct {
		*adviceShop
		unit int // 1 for dollars, 100 for rupees
	}
	money := func(s shop, v float64) string { return fmt.Sprintf("%.2f", v*float64(s.unit)) }
	add := func(s shop, name string, price, cost float64, stock int) int {
		return s.product(name, money(s, price), money(s, cost), stock, "2026-01-05 09:00")
	}
	bought := func(s shop, id int, cost float64, ago int) {
		s.seq++
		s.exec(`INSERT INTO stock_receipts (workspace_id, product_id, packs, units, pack_cost, unit_cost, cost_before, cost_after, stock_before, request_key, created_at)
			VALUES ($1, $2, 1, 1, $3::numeric, $3::numeric, 0, 0, 0, $4, $5::timestamp AT TIME ZONE 'America/Chicago')`, s.ws, id, money(s, cost), fmt.Sprintf("scenario-key-%06d", s.seq), day(ago, "08:00"))
	}
	// daily sells n a day for eight weeks, up to and including yesterday.
	daily := func(s shop, id, n int, price, cost float64) {
		c := ""
		if cost > 0 {
			c = money(s, cost)
		}
		for d := 56; d >= 1; d-- {
			s.sale(day(d, "12:00"), id, n, 1, money(s, price), "0", c)
		}
	}
	owes := func(s shop, amount float64) {
		o, _ := s.sale("2026-10-01 12:00", s.id(`SELECT MIN(id) FROM products WHERE workspace_id = $1`, s.ws), 1, 1, money(s, amount), "0", "")
		s.exec(`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount) VALUES ($1, 1, $2, '2026-10-01', '2026-11-01', $3::numeric)`, s.ws, o, money(s, amount))
	}
	for _, tc := range []struct {
		name, industry string
		build          func(shop)
		want           []string // kind:product, sorted
		gaps           []string
		forecast       bool
	}{
		{"healthy", retail, func(s shop) {
			for i := range 6 {
				id := add(s, fmt.Sprint("Good ", i), 2, 1.2, 120)
				bought(s, id, 1.2, 20)
				daily(s, id, 3, 2, 1.2)
			}
		}, nil, []string{"Enter last month's bills"}, true},
		{"troubled", retail, func(s shop) {
			fine := add(s, "Fine", 10, 6, 120)
			bought(s, fine, 6, 20)
			daily(s, fine, 5, 10, 6)
			loss := add(s, "Loss", 5, 6, 60)
			bought(s, loss, 6, 20)
			daily(s, loss, 2, 5, 6)
			gone := add(s, "Gone", 10, 6, 0)
			s.countedEmpty(gone)
			daily(s, gone, 2, 10, 6)
			still := add(s, "Still", 30, 20, 40)
			s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at) VALUES ($1, $2, 40, 40, 'received', '2026-06-01')`, s.ws, still)
			owes(s, 300)
		}, []string{"not-selling:Still", "overdue:", "sold-below-cost:Loss", "sold-out:Gone"}, []string{"Enter last month's bills"}, false},
		{"brand new", retail, func(s shop) {
			id := s.product("Candle", money(s, 12), "0", 10, day(1, "09:00"))
			s.sale(day(1, "12:00"), id, 1, 1, money(s, 12), "0", "")
		}, nil, []string{"Record each sale", "Add what each one costs you", "Enter last month's bills", "Record a delivery with its cost"}, false},

		// A dish has a number of portions, which must never become advice
		// about buying, waste or money in stock.
		{"healthy", restaurant, func(s shop) {
			for i, portions := range []int{0, 3, 40, 9999} {
				daily(s, add(s, fmt.Sprint("Dish ", i), 14, 5, portions), 6, 14, 5)
			}
		}, nil, []string{"Enter last month's bills"}, false},
		{"troubled", restaurant, func(s shop) {
			daily(s, add(s, "Curry", 14, 5, 2), 8, 14, 5)
			daily(s, add(s, "Special", 9, 11, 9999), 3, 9, 11)
			soda := add(s, "Soda", 2, 1, 4) // a real good among dishes
			bought(s, soda, 1, 10)
			daily(s, soda, 5, 2, 1)
			// 135 portions fewer than yesterday isn't a loss.
			s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at)
				SELECT workspace_id, id, -135, 2, 'counted', '2026-12-20' FROM products WHERE workspace_id = $1 AND name = 'Curry'`, s.ws)
		}, []string{"reorder:Soda", "sold-below-cost:Special"}, []string{"Enter last month's bills"}, false},
		{"brand new", restaurant, func(s shop) {}, nil, []string{"Add what you sell"}, false},

		{"healthy", service, func(s shop) {
			daily(s, add(s, "Haircut", 30, 4, 9999), 5, 30, 4)
			daily(s, add(s, "Colour", 80, 20, 0), 1, 80, 20)
		}, nil, []string{"Enter last month's bills"}, false},
		{"troubled", service, func(s shop) {
			daily(s, add(s, "Haircut", 30, 4, 9999), 5, 30, 4)
			daily(s, add(s, "Massage", 60, 0, 9999), 1, 60, 0) // what it costs was never entered
			owes(s, 450)
		}, []string{"missing-cost:Massage", "overdue:"}, []string{"Add what each one costs you", "Enter last month's bills"}, false},
		{"brand new", service, func(s shop) {
			id := s.product("Consultation", money(s, 90), "0", 0, day(3, "09:00"))
			s.exec(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email) VALUES ($1, 'A', 'B', 'x', 'x@example.test')`, s.ws)
			s.sale(day(2, "12:00"), id, 1, 1, money(s, 15), "0", "")
		}, nil, []string{"Record each sale", "Add what each one costs you", "Enter last month's bills", "Have your team clock in"}, false},
	} {
		for _, cur := range []struct {
			code, symbol, never string
			unit                int
		}{{"USD", "$", "Rs", 1}, {"NPR", "Rs", "$", 100}} {
			t.Run(tc.industry+"/"+tc.name+"/"+cur.code, func(t *testing.T) {
				s := shop{newAdviceShop(t, pool, strings.ToLower(strings.ReplaceAll(tc.industry+tc.name+cur.code, " ", ""))+"@example.test"), cur.unit}
				s.exec(`UPDATE workspaces SET industry = $2, currency = $3 WHERE id = $1`, s.ws, tc.industry, cur.code)
				tc.build(s)
				f := s.facts(adviceNow)
				names := map[int]string{}
				for _, p := range f.Products {
					names[p.ID] = p.Name
				}
				var got []string
				items := advice.Recommend(f)
				for _, it := range items {
					name := names[it.Ref]
					if it.Kind == "overdue" {
						name = ""
					}
					got = append(got, it.Kind+":"+name)
				}
				slices.Sort(got)
				if !slices.Equal(got, tc.want) {
					t.Errorf("said %v, want %v", got, tc.want)
				}
				var gaps []string
				for _, g := range advice.Gaps(f) {
					gaps = append(gaps, g.Title)
				}
				if !slices.Equal(gaps, tc.gaps) {
					t.Errorf("asks for %v, want %v", gaps, tc.gaps)
				}
				if f.Forecast.Known() != tc.forecast {
					t.Errorf("forecast check: %+v", f.Forecast)
				}
				text := fmt.Sprintf("%+v %+v %s", items, advice.Gaps(f), f.Forecast.Text())
				for _, span := range []advice.Span{advice.Day, advice.Week, advice.Month} {
					b, err := NewAdviceRepository(pool).Brief(context.Background(), s.ws, s.owner, adviceNow, span)
					if err != nil {
						t.Fatal(err)
					}
					text += fmt.Sprintf(" %+v %+v", b.Changes, advice.NextSteps(b.Tomorrow, items, f.Money))
				}
				if strings.Contains(text, cur.never) || !strings.Contains(text, cur.symbol) {
					t.Errorf("wrong currency in: %.1500s", text)
				}
			})
		}
	}
}

// A few rupees lost are not worth an owner's time; the same number of
// dollars are.
func TestAdviceScaleOfCurrency(t *testing.T) {
	pool := advicePool(t)
	for code, want := range map[string]int{"USD": 1, "NPR": 0} {
		s := newAdviceShop(t, pool, strings.ToLower(code)+"-scale@example.test")
		s.exec(`UPDATE workspaces SET currency = $2 WHERE id = $1`, s.ws, code)
		id := s.product("Tea", "20.00", "25.00", 60, "2026-01-05 09:00")
		s.sale("2026-12-10 12:00", id, 10, 1, "20.00", "0", "25.00") // 50 lost
		n := 0
		for _, it := range advice.Recommend(s.facts(adviceNow)) {
			if it.Kind == "sold-below-cost" {
				n++
			}
		}
		if n != want {
			t.Errorf("%s: %d items", code, n)
		}
	}
}

func TestForecastCheckUsesOnlyWhatWasKnown(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "forecast@example.test")
	var ids []int
	for i := range 7 {
		id := s.product(fmt.Sprint("P", i), "2.00", "1.20", 100, "2026-01-05 09:00")
		ids = append(ids, id)
		s.sale("2026-11-10 12:00", id, 28, 1, "2.00", "0", "1.20")
	}
	for i, n := range []int{28, 22, 35, 20, 60, 28, 28} { // close, close, close, off, off, ran out, close
		s.sale("2026-12-10 12:00", ids[i], n, 1, "2.00", "0", "1.20")
	}
	s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at) VALUES ($1, $2, -1, 0, 'sale', '2026-12-05')`, s.ws, ids[5])
	want := advice.Forecast{Products: 6, Close: 4, Expected: 168, Sold: 193, LeftOut: 1}
	if got := s.facts(adviceNow).Forecast; got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	// A sale of 10 November typed in last week wasn't known then, and a
	// voided one never happened.
	late, _ := s.sale("2026-11-10 13:00", ids[0], 500, 1, "2.00", "0", "1.20")
	s.exec(`UPDATE orders SET created_at = '2026-12-15' WHERE id = $1`, late)
	o, i := s.sale("2026-12-11 13:00", ids[1], 500, 1, "2.00", "0", "1.20")
	s.refund("2026-12-11 13:05", o, i, 500, 100000, 60000)
	s.exec(`UPDATE sale_reversals SET kind = 'void' WHERE order_id = $1`, o)
	if got := s.facts(adviceNow).Forecast; got != want {
		t.Errorf("a later record changed it: %+v", got)
	}
	if text := want.Text(); !strings.Contains(text, "expected you to sell 168 units of 6 products. You sold 193. For 4 of the 6") {
		t.Errorf("%q", text)
	}
}
