package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/advice"
)

// adviceShop is a business with raw records at known dates. Times are in
// its own zone, Chicago, so a late sale falls on the next UTC day.
type adviceShop struct {
	t             *testing.T
	pool          *pgxpool.Pool
	ws, owner     int
	customer, seq int
}

func (s *adviceShop) id(sql string, args ...any) int {
	s.t.Helper()
	var id int
	if err := s.pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		s.t.Fatalf("%s: %v", sql, err)
	}
	return id
}

func (s *adviceShop) exec(sql string, args ...any) {
	s.t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatalf("%s: %v", sql, err)
	}
}

func newAdviceShop(t *testing.T, pool *pgxpool.Pool, email string) *adviceShop {
	t.Helper()
	s := &adviceShop{t: t, pool: pool, ws: newWorkspace(t, context.Background(), pool, email).ID}
	s.exec(`UPDATE workspaces SET time_zone = 'America/Chicago' WHERE id = $1`, s.ws)
	s.owner = s.id(`SELECT user_id FROM workspace_members WHERE workspace_id = $1`, s.ws)
	s.customer = s.id(`INSERT INTO customers (workspace_id, first_name, last_name, company) VALUES ($1, 'Rosa', 'Diaz', '') RETURNING id`, s.ws)
	return s
}

func (s *adviceShop) product(name, price, cost string, stock int, added string) int {
	s.seq++
	return s.id(`INSERT INTO products (workspace_id, sku, name, price, cost, stock_quantity, created_at)
		VALUES ($1, $2, $3, $4::numeric, $5::numeric, $6, $7::timestamp AT TIME ZONE 'America/Chicago') RETURNING id`,
		s.ws, fmt.Sprintf("A%d", s.seq), name, price, cost, stock, added)
}

// countedEmpty records that someone counted product and found none. Without
// it a 0 is a blank, and no stock advice rests on it (#1650).
func (s *adviceShop) countedEmpty(product int) {
	count := s.id(`INSERT INTO stock_counts (workspace_id, status, note, created_email, posted_email, posted_at)
		VALUES ($1, 'posted', 'x', 'x', 'x', NOW()) RETURNING id`, s.ws)
	s.exec(`INSERT INTO stock_count_lines (count_id, product_id, expected, counted, applied_change) VALUES ($1, $2, 0, 0, 0)`, count, product)
}

// sale records one fulfilled counter sale of qty packs of units each, with
// a whole-order discount. cost "" captures none.
func (s *adviceShop) sale(at string, product, qty, units int, price, off, cost string) (order, item int) {
	s.seq++
	order = s.id(`INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, discount, tax, total, created_at)
		VALUES ($1, $2, $3, $4::timestamp::date, 'fulfilled', $5::int * $6::numeric, $7::numeric, 1, $5::int * $6::numeric - $7::numeric + 1,
		        $4::timestamp AT TIME ZONE 'America/Chicago') RETURNING id`, s.ws, s.seq, s.customer, at, qty, price, off)
	item = s.id(`INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total, pack_units, unit_cost_snapshot)
		VALUES ($1, $2, 'x', 'x', $3::int, $4::numeric, $3::int * $4::numeric, $5, NULLIF($6, '')::numeric) RETURNING id`, order, product, qty, price, units, cost)
	return order, item
}

func (s *adviceShop) refund(at string, order, item, qty int, netCents, costCents int64) {
	s.seq++
	r := s.id(`INSERT INTO sale_reversals (order_id, token, confirmation, kind, reversal_date, reason, actor_email, net_cents, tax_cents, created_at)
		VALUES ($1, $2, repeat('c', 64), 'refund', $3::timestamp::date, 'r', 'x', $4, 0, $3::timestamp AT TIME ZONE 'America/Chicago') RETURNING id`,
		order, fmt.Sprint("t", s.seq), at, netCents)
	s.exec(`INSERT INTO sale_reversal_items (reversal_id, item_id, quantity, restocked, cost_cents) VALUES ($1, $2, $3, true, $4)`, r, item, qty, costCents)
}

func (s *adviceShop) facts(now time.Time) *advice.Facts {
	s.t.Helper()
	f, err := NewAdviceRepository(s.pool).Facts(context.Background(), s.ws, s.owner, now)
	if err != nil {
		s.t.Fatal(err)
	}
	return f
}

func advicePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(context.Background(), "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	return pool
}

// adviceNow is 23 Dec 2026, 3 PM in Chicago: the recent period is
// 25 Nov to 22 Dec, the earlier one 28 Oct to 24 Nov.
var adviceNow = time.Date(2026, 12, 23, 21, 0, 0, 0, time.UTC)

func TestAdviceFactsAreExact(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "advice@example.test")
	cola := s.product("Cola", "2.00", "1.20", 60, "2026-01-05 09:00")

	// Recent: 3 packs of 6 at $10 less $3 off = $27 net, cost 18 x $1.20.
	o, i := s.sale("2026-11-25 00:10", cola, 3, 6, "10.00", "3.00", "1.20")
	// The last moment of the recent period; already the 23rd in UTC.
	s.sale("2026-12-22 23:50", cola, 2, 1, "2.00", "0", "1.20")
	// Outside it: today, and the day before it began.
	s.sale("2026-12-23 09:00", cola, 50, 1, "2.00", "0", "1.20")
	s.sale("2026-11-24 23:50", cola, 4, 1, "2.00", "0", "1.20")
	// One pack back: a third of $27, and its captured cost. That pack and
	// today's are on the shelf again, so one of the three stayed sold.
	s.refund("2026-12-01 12:00", o, i, 1, 900, 720)
	// A refund today is not in the period.
	s.refund("2026-12-23 10:00", o, i, 1, 900, 720)

	f := s.facts(adviceNow)
	if len(f.Products) != 1 {
		t.Fatalf("products: %+v", f.Products)
	}
	p := f.Products[0]
	want := advice.Sales{Units: 14, ReturnedUnits: 6, NetCents: 2700 + 400 - 900, CostCents: 2160 + 240 - 720, CostKnown: true,
		SoldUnits: 20, OwnReturnedUnits: 6, KeptUnits: 8, KeptNetCents: 1300, KeptCostCents: 960}
	if p.Recent != want {
		t.Errorf("recent %+v, want %+v", p.Recent, want)
	}
	if want := (advice.Sales{Units: 4, NetCents: 800, CostCents: 480, CostKnown: true, SoldUnits: 4, KeptUnits: 4, KeptNetCents: 800, KeptCostCents: 480}); p.Prior != want {
		t.Errorf("prior %+v, want %+v", p.Prior, want)
	}
	if f.Recent.NetCents != want.NetCents || f.Recent.CostCents != want.CostCents || !f.Recent.CostKnown || f.Recent.Orders != 2 ||
		f.Recent.DiscountCents != 300 || f.Recent.ListCents != 3400 {
		t.Errorf("business %+v", f.Recent)
	}
	if p.DaysOnFile != 352 || p.LastSold.Format(time.DateOnly) != "2026-12-23" {
		t.Errorf("days on file %d, last sold %s", p.DaysOnFile, p.LastSold)
	}
	// The business figure and the existing profit report agree.
	profit, err := readProfit(context.Background(), pool, s.ws, f.From, f.To)
	if err != nil || profit.RevenueCents != f.Recent.NetCents || profit.KnownCostCents != f.Recent.CostCents {
		t.Errorf("profit report %+v, %v; advice %+v", profit, err, f.Recent)
	}

	// A line without a captured cost makes it unknown, never zero.
	s.sale("2026-12-10 12:00", cola, 1, 1, "2.00", "0", "")
	f = s.facts(adviceNow)
	if f.Products[0].Recent.CostKnown || f.Recent.CostKnown {
		t.Errorf("a missing cost was taken as known")
	}
}

func TestAdviceBuyingFacts(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "buying@example.test")
	cola := s.product("Cola", "2.00", "1.20", 5, "2026-01-05 09:00")
	acme := s.id(`INSERT INTO suppliers (workspace_id, name, lead_time_days) VALUES ($1, 'Acme', 3) RETURNING id`, s.ws)
	best := s.id(`INSERT INTO suppliers (workspace_id, name, lead_time_days) VALUES ($1, 'Best', 9) RETURNING id`, s.ws)
	po := func(n, supplier int, status string, expected any, ordered, received, cancelled int, cents int64) (order, line int) {
		order = s.id(`INSERT INTO purchase_orders (workspace_id, supplier_id, number, status, expected_on, request_key)
			VALUES ($1, $2, $3, $4, $5::text::date, $6) RETURNING id`, s.ws, supplier, n, status, expected, fmt.Sprintf("request-key-%06d", n))
		line = s.id(`INSERT INTO purchase_order_lines (workspace_id, po_id, product_id, ordered_units, received_units, cancelled_units, unit_cost_cents)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, s.ws, order, cola, ordered, received, cancelled, cents)
		return order, line
	}
	_, l1 := po(1, best, "received", nil, 10, 10, 0, 100)
	_, l2 := po(2, acme, "partly_received", "2026-12-20", 24, 10, 2, 120)
	po(3, acme, "draft", nil, 7, 0, 0, 120)
	po(4, best, "cancelled", nil, 99, 0, 99, 1)
	receipt := func(key string, line int, cost, at string) {
		s.exec(`INSERT INTO stock_receipts (workspace_id, product_id, packs, units, pack_cost, unit_cost, cost_before, cost_after, stock_before, request_key, po_line_id, created_at)
			VALUES ($1, $2, 10, 10, round($3::numeric, 2), $3::numeric, 0, 0, 0, $4, $5, $6::timestamp AT TIME ZONE 'America/Chicago')`, s.ws, cola, cost, key, line, at)
	}
	receipt("receipt-key-000001", l1, "1.0050", "2026-11-01 10:00")
	receipt("receipt-key-000002", l2, "1.2000", "2026-12-15 10:00")
	po(5, acme, "approved", nil, 8, 0, 0, 120) // approved, never sent
	count := func(change int, at string) {
		s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at)
			VALUES ($1, $2, $3, 5, 'counted', $4::timestamp AT TIME ZONE 'America/Chicago')`, s.ws, cola, change, at)
	}
	// Before the first count, so it explains nothing about it.
	s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at)
		VALUES ($1, $2, 5, 5, 'correction', '2026-12-04 08:00'::timestamp AT TIME ZONE 'America/Chicago')`, s.ws, cola)
	count(-9, "2026-12-05 10:00")
	count(2, "2026-12-12 10:00")
	count(-50, "2026-11-20 10:00") // before the period
	// Found again today: a correction after the period still counts.
	s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at)
		VALUES ($1, $2, 3, 5, 'correction', '2026-12-23 08:00'::timestamp AT TIME ZONE 'America/Chicago')`, s.ws, cola)

	f := s.facts(adviceNow)
	p := f.Products[0]
	if p.OnOrder != 12 || p.Unsent != 15 || p.LeadDays != 3 || p.CountedShort != 4 || p.CountedShortEvents != 2 {
		t.Errorf("%+v", p)
	}
	// A shelf counted 20 too high, then counted again: nothing is missing.
	watch := s.product("Watch", "80.00", "40.00", 20, "2026-01-05 09:00")
	for at, change := range map[string]int{"2026-12-08 10:00": 20, "2026-12-09 10:00": -20} {
		s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at)
			VALUES ($1, $2, $3, 40, 'counted', $4::timestamp AT TIME ZONE 'America/Chicago')`, s.ws, watch, change, at)
	}
	for _, w := range s.facts(adviceNow).Products {
		if w.ID == watch && w.CountedShort != 0 {
			t.Errorf("a recount was taken for a loss of %d", w.CountedShort)
		}
	}
	if len(p.Purchases) != 2 || p.Purchases[0].Supplier != "Acme" || p.Purchases[0].UnitCents != 120 || p.Purchases[1].UnitCents != 100.5 {
		t.Errorf("deliveries %+v", p.Purchases)
	}
	if len(f.LateOrders) != 1 || f.LateOrders[0].Number != 2 || f.LateOrders[0].DaysLate != 3 || f.LateOrders[0].Units != 12 || f.LateOrders[0].CostCents != 1440 {
		t.Errorf("late %+v", f.LateOrders)
	}
}

func TestAdviceIsolationAndAccess(t *testing.T) {
	pool := advicePool(t)
	ctx := context.Background()
	a, b := newAdviceShop(t, pool, "a@example.test"), newAdviceShop(t, pool, "b@example.test")
	repo := NewAdviceRepository(pool)
	mine := a.product("Mine", "2.00", "1.20", 60, "2026-01-05 09:00")
	a.sale("2026-12-10 12:00", mine, 5, 1, "2.00", "0", "1.20")
	snapshot := func() string {
		out := fmt.Sprintf("%+v %+v", advice.Recommend(a.facts(adviceNow)), a.facts(adviceNow).Products)
		for _, span := range []advice.Span{advice.Day, advice.Week, advice.Month} {
			br, err := repo.Brief(ctx, a.ws, a.owner, adviceNow, span)
			if err != nil {
				t.Fatal(err)
			}
			out += fmt.Sprintf("%+v", br)
		}
		return out
	}
	before := snapshot()
	// Everything the other business could have.
	theirs := b.product("Theirs", "1.00", "9.00", 0, "2026-01-05 09:00")
	for d := 1; d <= 27; d++ {
		b.sale(time.Date(2026, 12, 23-d, 15, 0, 0, 0, time.UTC).Format("2006-01-02 15:04"), theirs, 9, 1, "1.00", "0", "9.00")
	}
	o, _ := b.sale("2026-12-01 12:00", theirs, 100, 1, "1.00", "0", "9.00")
	b.exec(`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount) VALUES ($1, 1, $2, '2026-12-01', '2026-12-02', 101)`, b.ws, o)
	b.exec(`INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'x', '2026-12-24')`, b.ws)
	if after := snapshot(); after != before {
		t.Fatalf("another business changed the advice:\n%s\n%s", before, after)
	}
	if got := advice.Recommend(b.facts(adviceNow)); len(got) == 0 || strings.Contains(fmt.Sprintf("%+v", got), "Mine") {
		t.Fatalf("other business: %+v", got)
	}
	// Nobody but the owner, whatever the caller passes.
	member := a.id(`INSERT INTO users (email) VALUES ('admin@example.test') RETURNING id`)
	a.exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, a.ws, member)
	for _, who := range []int{member, b.owner, 0} {
		if _, err := repo.Facts(ctx, a.ws, who, adviceNow); !errors.Is(err, ErrAdviceOwner) {
			t.Errorf("user %d read the advice: %v", who, err)
		}
		if _, err := repo.Brief(ctx, a.ws, who, adviceNow, advice.Day); !errors.Is(err, ErrAdviceOwner) {
			t.Errorf("user %d read the brief: %v", who, err)
		}
	}
}

func TestBriefComparesTheSameHours(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "brief@example.test")
	cola := s.product("Cola", "2.00", "1.20", 500, "2026-01-05 09:00")
	s.sale("2026-12-23 10:00", cola, 20, 1, "2.00", "0", "1.20") // $40 by 3 PM
	for _, d := range []string{"2026-12-16", "2026-12-09", "2026-12-02"} {
		s.sale(d+" 10:00", cola, 10, 1, "2.00", "0", "1.20")  // $20 by 3 PM
		s.sale(d+" 19:00", cola, 100, 1, "2.00", "0", "1.20") // and $200 after it
	}
	repo := NewAdviceRepository(pool)
	b, err := repo.Brief(context.Background(), s.ws, s.owner, adviceNow, advice.Day)
	if err != nil {
		t.Fatal(err)
	}
	if c := b.Changes[0]; c.Now != "$40.00" || c.Usual != "$20.00" || c.State != "better" {
		t.Errorf("today: %+v", c)
	}
	b, err = repo.Brief(context.Background(), s.ws, s.owner, adviceNow, advice.Week)
	if err != nil {
		t.Fatal(err)
	}
	// 16 to 22 Dec against 9 to 15 Dec: one such day each, today left out.
	if c := b.Changes[0]; b.From.Format(time.DateOnly) != "2026-12-16" || c.Now != "$220.00" || c.Usual != "$220.00" || c.State != "steady" {
		t.Errorf("week from %s: %+v", b.From, c)
	}
}

func TestAdviceBooks(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "books@example.test")
	if f := s.facts(adviceNow); f.Books != nil {
		t.Fatalf("figures from empty books: %+v", f.Books)
	}
	ctx := context.Background()
	other := newAdviceShop(t, pool, "books-b@example.test")
	pay := func(s *adviceShop, key, code string, cents int64, day string) {
		t.Helper()
		if err := accounting.SeedCatalog(ctx, pool, int64(s.ws)); err != nil {
			t.Fatal(err)
		}
		on, _ := time.Parse(time.DateOnly, day)
		account := func(code string) int64 {
			return int64(s.id(`SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = $2`, s.ws, code))
		}
		if _, err := accounting.Post(ctx, pool, accounting.Journal{WorkspaceID: int64(s.ws), Date: on, SourceKey: key, Description: "x",
			Lines: []accounting.Line{{AccountID: account(code), DebitCents: cents}, {AccountID: account("1100"), CreditCents: cents}}}); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range []string{"2026-08-10", "2026-09-10", "2026-10-31", "2026-11-01"} {
		pay(s, fmt.Sprint("rent", i), "6150", 100000, m)
	}
	pay(s, "ads0", "6210", 30000, "2026-10-05")
	pay(s, "ads1", "6210", 50000, "2026-11-30")
	pay(s, "ads2", "6210", 999900, "2026-12-01") // this month isn't over
	pay(other, "b", "6210", 7777700, "2026-11-10")
	cola := s.product("Cola", "2.00", "1.20", 500, "2026-01-05 09:00")
	s.sale("2026-11-30 23:30", cola, 100, 1, "2.00", "0", "1.20")
	s.sale("2026-12-01 00:10", cola, 100, 1, "2.00", "0", "1.20")
	pay(s, "tax", "8140", 40000, "2026-11-20") // income tax isn't a running cost
	b := s.facts(adviceNow).Books
	if b != nil && (b.DaysWithSales != 1 || b.SoldBefore) {
		t.Errorf("sales days %d, before %v", b.DaysWithSales, b.SoldBefore)
	}
	if b == nil || b.Month.Format("2006-01") != "2026-11" || b.OperatingCents != 150000 || b.SalesCents != 20000 || b.GrossCents != 8000 || !b.GrossKnown || len(b.Accounts) != 2 {
		t.Fatalf("%+v", b)
	}
	for _, a := range b.Accounts {
		if (a.Cents == 100000 && (a.AvgCents != 100000 || a.Months != 3)) || (a.Cents == 50000 && (a.AvgCents != 30000 || a.Months != 1)) {
			t.Errorf("%+v", a)
		}
	}
}

func TestAdviceHours(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "hours@example.test")
	cola := s.product("Cola", "2.00", "1.20", 500, "2026-01-05 09:00")
	o, i := s.sale("2026-12-10 23:59", cola, 10, 1, "2.00", "0", "1.20")
	s.refund("2026-12-11 08:00", o, i, 4, 800, 480) // counted against the hour it was sold
	staff := s.id(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email) VALUES ($1, 'A', 'B', 'x', 'x@example.test') RETURNING id`, s.ws)
	// 10:30 PM to 12:15 AM, over midnight.
	s.exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, '2026-12-10 22:30'::timestamp AT TIME ZONE 'America/Chicago', '2026-12-11 00:15'::timestamp AT TIME ZONE 'America/Chicago')`, staff)
	// Forgot to clock out for a day and a half.
	s.exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, '2026-12-14 09:00'::timestamp AT TIME ZONE 'America/Chicago', '2026-12-15 21:00'::timestamp AT TIME ZONE 'America/Chicago')`, staff)
	got := map[int]advice.Hour{}
	for _, h := range s.facts(adviceNow).Hours {
		got[h.Hour] = h
	}
	if len(got) != 3 || got[22].StaffMinutes != 30 || got[23].StaffMinutes != 60 || got[0].StaffMinutes != 15 {
		t.Fatalf("%+v", got)
	}
	if h := got[23]; h.Orders != 1 || h.NetCents != 1200 || h.CostCents != 720 || !h.CostKnown || h.Days != 1 {
		t.Errorf("11 PM: %+v", h)
	}
}

// A dish, a service and a product whose stock can't be a shelf's aren't
// goods; anything that was ever delivered is.
func TestAdviceGoods(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "goods@example.test")
	a := s.product("Cola", "2.00", "1.20", 5, "2026-01-05 09:00")
	hours := s.product("Haircut", "30.00", "5.00", 9999, "2026-01-05 09:00")
	quote := s.product("Fence", "0", "0", 5, "2026-01-05 09:00")
	s.exec(`UPDATE products SET online_inquiry = true WHERE id = $1`, quote)
	goods := func() map[int]bool {
		out := map[int]bool{}
		for _, p := range s.facts(adviceNow).Products {
			out[p.ID] = p.Goods
		}
		return out
	}
	if g := goods(); !g[a] || g[hours] || g[quote] {
		t.Errorf("shop: %v", g)
	}
	s.exec(`UPDATE workspaces SET industry = 'Restaurant & food service' WHERE id = $1`, s.ws)
	if g := goods(); g[a] {
		t.Errorf("a restaurant's dish was taken for goods")
	}
	// Portions typed in as a delivery carry no cost.
	s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason) VALUES ($1, $2, 5, 5, 'received')`, s.ws, a)
	if g := goods(); g[a] {
		t.Errorf("a dish's portions were taken for goods")
	}
	s.exec(`INSERT INTO stock_receipts (workspace_id, product_id, packs, units, pack_cost, unit_cost, cost_before, cost_after, stock_before, request_key)
		VALUES ($1, $2, 5, 5, 1, 1, 0, 1, 0, 'receipt-key-000009')`, s.ws, a)
	if g := goods(); !g[a] {
		t.Errorf("a delivered product isn't goods")
	}
}

// A sale rung up by mistake and voided never happened: it is no loss, no
// thin margin and no return.
func TestAdviceIgnoresVoidedSales(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "void@example.test")
	vape := s.product("Vape", "20.00", "12.00", 60, "2026-01-05 09:00")
	s.sale("2026-12-10 12:00", vape, 5, 1, "20.00", "0", "12.00")
	o, i := s.sale("2026-12-11 12:00", vape, 10, 1, "20.00", "200.00", "12.00")
	s.refund("2026-12-11 12:05", o, i, 10, 0, 12000)
	s.exec(`UPDATE sale_reversals SET kind = 'void' WHERE order_id = $1`, o)
	f := s.facts(adviceNow)
	want := advice.Sales{Units: 5, NetCents: 10000, CostCents: 6000, CostKnown: true, SoldUnits: 5, KeptUnits: 5, KeptNetCents: 10000, KeptCostCents: 6000}
	if got := f.Products[0].Recent; got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	for _, it := range advice.Recommend(f) {
		if it.Kind == "sold-below-cost" || it.Kind == "many-returns" {
			t.Errorf("a voided sale: %+v", it)
		}
	}
}

func TestAdviceDecisionsAndOutcomes(t *testing.T) {
	pool := advicePool(t)
	ctx := context.Background()
	s, b := newAdviceShop(t, pool, "decide@example.test"), newAdviceShop(t, pool, "decide-b@example.test")
	repo := NewAdviceRepository(pool)
	cola := s.product("Cola", "1.00", "1.20", 60, "2026-01-05 09:00")
	s.sale("2026-12-01 12:00", cola, 100, 1, "1.00", "0", "1.20") // $20 lost
	const kind = "sold-below-cost"
	open := func(now time.Time) bool {
		t.Helper()
		ds, err := repo.Decisions(ctx, s.ws, s.owner, now)
		if err != nil {
			t.Fatal(err)
		}
		f := s.facts(now)
		for _, it := range advice.Open(advice.Recommend(f), ds, f.Today, f.Scale) {
			if it.Kind == kind {
				return true
			}
		}
		return false
	}
	// seen answers what the page shows now.
	seen := func(shop *adviceShop, who int, now time.Time, kind string, ref int, status string) error {
		a := Answer{Kind: kind, Ref: ref, Status: status, Urgency: advice.Now, WorthCents: 1 << 40}
		return repo.Decide(ctx, shop.ws, who, now, a)
	}
	rows := func() int { return s.id(`SELECT COUNT(*) FROM advice_decisions`) }

	// Only the owner of this business, and only what the records support.
	admin := s.id(`INSERT INTO users (email) VALUES ('decide-admin@example.test') RETURNING id`)
	s.exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, s.ws, admin)
	for _, who := range []int{admin, b.owner, 0} {
		if err := seen(s, who, adviceNow, kind, cola, advice.Approved); !errors.Is(err, ErrAdviceOwner) {
			t.Errorf("user %d answered: %v", who, err)
		}
	}
	if err := seen(b, b.owner, adviceNow, kind, cola, advice.Approved); !errors.Is(err, ErrAdviceGone) {
		t.Errorf("another business's product: %v", err)
	}
	if err := seen(s, s.owner, adviceNow, "waste", cola, advice.Approved); !errors.Is(err, ErrAdviceGone) {
		t.Errorf("a recommendation nobody made: %v", err)
	}
	if err := seen(s, s.owner, adviceNow, kind, cola, "pending"); err == nil || rows() != 0 {
		t.Errorf("invalid answer: %v, %d rows", err, rows())
	}

	// Postponed: a double tap is one answer, another answer the same day is refused.
	for range 2 {
		if err := seen(s, s.owner, adviceNow, kind, cola, advice.Postponed); err != nil {
			t.Fatal(err)
		}
	}
	if err := seen(s, s.owner, adviceNow, kind, cola, advice.Approved); !errors.Is(err, ErrAdviceGone) || rows() != 1 {
		t.Errorf("second answer: %v, %d rows", err, rows())
	}
	if open(adviceNow) || open(adviceNow.AddDate(0, 0, 5)) {
		t.Error("a postponed recommendation is still shown")
	}
	s.exec(`UPDATE advice_decisions SET decided_on = decided_on - 7, ask_again_on = ask_again_on - 7`)
	if !open(adviceNow) {
		t.Error("it didn't come back on its date")
	}
	s.exec(`UPDATE advice_decisions SET decided_on = decided_on + 7, ask_again_on = ask_again_on + 7`)
	// Much worse: it comes back before its date.
	s.sale("2026-12-20 12:00", cola, 300, 1, "1.00", "0", "1.20")
	if !open(adviceNow) {
		t.Error("a loss four times as large stayed hidden")
	}

	// Approved, then measured over the four whole weeks after.
	s.exec(`DELETE FROM advice_decisions`)
	if err := seen(s, s.owner, adviceNow, kind, cola, advice.Approved); err != nil {
		t.Fatal(err)
	}
	s.sale("2026-12-23 20:00", cola, 7, 1, "9.00", "0", "1.20")   // the day itself: on neither side
	s.sale("2026-12-24 00:05", cola, 50, 1, "2.00", "0", "1.20")  // first day after: $40
	s.sale("2027-01-20 23:55", cola, 10, 1, "2.00", "0", "1.20")  // last day: $8
	s.sale("2027-01-21 00:05", cola, 999, 1, "9.00", "0", "1.20") // too late
	b.sale("2027-01-05 12:00", b.product("Other", "9.00", "1.00", 5, "2026-01-05 09:00"), 9, 1, "9.00", "0", "1.00")
	outcome := func(now time.Time) string {
		t.Helper()
		ds, err := repo.Decisions(ctx, s.ws, s.owner, now)
		if err != nil || len(ds) != 1 {
			t.Fatalf("%+v, %v", ds, err)
		}
		return ds[0].Outcome(s.facts(now).Today, s.facts(now).Money)
	}
	if got := outcome(adviceNow.AddDate(0, 0, 10)); !strings.HasPrefix(got, "Too early to say: 9 days of 28 days") || strings.Contains(got, "$40") {
		t.Errorf("early: %q", got)
	}
	if got := outcome(adviceNow.AddDate(0, 0, 28)); !strings.HasPrefix(got, "Too early") { // 20 Jan isn't over
		t.Errorf("the last day still running: %q", got)
	}
	// 400 sold at a 20 cent loss each before.
	if got := outcome(adviceNow.AddDate(0, 0, 29)); got != "It earned -$80.00 after its cost in the four weeks before, and $48.00 in the four weeks after. Refunds count on the day they were given." {
		t.Errorf("measured: %q", got)
	}
	s.sale("2027-01-10 12:00", cola, 1, 1, "2.00", "0", "")
	if got := outcome(adviceNow.AddDate(0, 0, 29)); !strings.HasPrefix(got, "It can't be measured") {
		t.Errorf("a cost missing since: %q", got)
	}
	if ds, err := repo.Decisions(ctx, b.ws, b.owner, adviceNow); err != nil || len(ds) != 0 {
		t.Errorf("another business sees answers: %+v, %v", ds, err)
	}
}

// An answer is to what the owner saw, results are never lost, and a month
// or a merged customer is followed correctly.
func TestAdviceAnswersMeanWhatWasShown(t *testing.T) {
	pool := advicePool(t)
	ctx := context.Background()
	s := newAdviceShop(t, pool, "shown@example.test")
	repo := NewAdviceRepository(pool)
	list := func(now time.Time) (map[string]advice.Item, []advice.Decision) {
		t.Helper()
		ds, err := repo.Decisions(ctx, s.ws, s.owner, now)
		if err != nil {
			t.Fatal(err)
		}
		f, out := s.facts(now), map[string]advice.Item{}
		for _, it := range advice.Open(advice.Recommend(f), ds, f.Today, f.Scale) {
			out[it.Kind] = it
		}
		return out, ds
	}
	answer := func(now time.Time, it advice.Item, status string) error {
		return repo.Decide(ctx, s.ws, s.owner, now, Answer{Kind: it.Kind, Period: it.Period, Ref: it.Ref, Status: status, Urgency: it.Urgency, WorthCents: it.BenefitCents, Size: it.Size})
	}
	cola := s.product("Cola", "2.00", "1.20", 26, "2026-01-05 09:00")
	for d := 1; d <= 27; d++ {
		s.sale(time.Date(2026, 12, 23-d, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)+" 12:00", cola, 2, 1, "2.00", "0", "1.20")
	}
	invoice := func(n int, amount string) {
		o, _ := s.sale("2026-10-01 12:00", cola, 1, 1, amount, "0", "1.20")
		s.exec(`INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount) VALUES ($1, $2, $3, '2026-10-01', '2026-11-01', $4::numeric)`, s.ws, n, o, amount)
	}
	invoice(1, "30")
	shown, _ := list(adviceNow)

	// The debt grows from $30 to $5,030 while the page is open.
	invoice(2, "5000")
	if err := answer(adviceNow, shown["overdue"], advice.Rejected); !errors.Is(err, ErrAdviceGone) {
		t.Errorf("an answer to $30 was taken for $5,030: %v", err)
	}
	// Turned down with time to spare, then a day of stock left.
	if shown["reorder"].Urgency != advice.Soon {
		t.Fatalf("%+v", shown["reorder"])
	}
	if err := answer(adviceNow, shown["reorder"], advice.Rejected); err != nil {
		t.Fatal(err)
	}
	if now, _ := list(adviceNow); now["reorder"].Kind != "" {
		t.Error("a turned-down recommendation is still shown")
	}
	s.exec(`UPDATE products SET stock_quantity = 2 WHERE id = $1`, cola)
	now, _ := list(adviceNow)
	if now["reorder"].Urgency != advice.Now {
		t.Error("it became urgent and stayed hidden")
	}
	// It can be answered again the same day.
	if err := answer(adviceNow, now["reorder"], advice.Approved); err != nil {
		t.Errorf("answering what is shown: %v", err)
	}
	// Another answer from an old tab doesn't replace the approval.
	if err := answer(adviceNow.AddDate(0, 0, 1), now["reorder"], advice.Rejected); !errors.Is(err, ErrAdviceGone) {
		t.Errorf("an old tab replaced the approval: %v", err)
	}
	// Once the result is in, postponing the next one keeps it.
	later := adviceNow.AddDate(0, 0, 29)
	s.exec(`INSERT INTO advice_decisions (workspace_id, kind, ref, title, status, decided_on, ask_again_on, worth_cents, urgency)
		VALUES ($1, 'reorder', $2, 'x', 'postponed', '2027-01-21', '2027-01-28', 0, 1)`, s.ws, cola)
	_, ds := list(later)
	kept := false
	for _, d := range ds {
		kept = kept || (d.Status == advice.Approved && d.AfterKnown)
	}
	if !kept {
		t.Errorf("the result is gone: %+v", ds)
	}

	// The customer is merged into another, who still owes it all.
	now, _ = list(adviceNow)
	if err := answer(adviceNow, now["overdue"], advice.Approved); err != nil {
		t.Fatal(err)
	}
	kept2 := s.id(`INSERT INTO customers (workspace_id, first_name, last_name, company) VALUES ($1, 'R', 'D', '') RETURNING id`, s.ws)
	s.exec(`UPDATE orders SET customer_id = $2 WHERE workspace_id = $1`, s.ws, kept2)
	s.exec(`INSERT INTO customer_merges (workspace_id, kept_customer_id, merged_customer_id) VALUES ($1, $2, $3)`, s.ws, kept2, s.customer)
	s.exec(`DELETE FROM customers WHERE id = $1`, s.customer)
	_, ds = list(adviceNow)
	for _, d := range ds {
		if d.Kind == "overdue" && (d.After != d.Baseline || d.Baseline != 503000 || !d.AfterKnown) {
			t.Errorf("after a merge: %+v", d)
		}
	}

	// November turned down says nothing about December.
	it := advice.Item{Kind: "break-even", Period: "2026-12", Urgency: advice.Now, BenefitCents: 100}
	nov := advice.Decision{Kind: "break-even", Period: "2026-11", Urgency: advice.Now, WorthCents: 1 << 40, AskAgain: later}
	if nov.Hides(it, adviceNow, 1) {
		t.Error("one month's answer hides the next")
	}
}

// Records from the second independent review (#1561).
func TestAdviceSecondReviewRecords(t *testing.T) {
	pool := advicePool(t)
	ctx := context.Background()
	repo := NewAdviceRepository(pool)
	brief := func(s *adviceShop, span advice.Span) Brief {
		t.Helper()
		b, err := repo.Brief(ctx, s.ws, s.owner, adviceNow, span)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	kinds := func(s *adviceShop) map[string]advice.Item {
		out := map[string]advice.Item{}
		for _, it := range advice.Recommend(s.facts(adviceNow)) {
			out[it.Kind] = it
		}
		return out
	}
	open := func(s *adviceShop, at string, product, qty int, price, channel, stage string) {
		t.Helper()
		o, _ := s.sale(at, product, qty, 1, price, "0", "1.20")
		s.exec(`UPDATE orders SET status = 'open', channel = $2 WHERE id = $1`, o, channel)
		if stage != "" {
			s.exec(`INSERT INTO pickup_workflows (order_id, stage) VALUES ($1, $2)`, o, stage)
		}
	}

	t.Run("a void is neither a refund nor a discount", func(t *testing.T) {
		s := newAdviceShop(t, pool, "r-void@example.test")
		p := s.product("Cola", "2.00", "1.20", 500, "2026-01-05 09:00")
		for _, d := range []string{"2026-12-02", "2026-12-09", "2026-12-16"} {
			s.sale(d+" 10:00", p, 50, 1, "2.00", "0", "1.20")
		}
		s.sale("2026-12-23 09:00", p, 50, 1, "2.00", "0", "1.20")
		o, i := s.sale("2026-12-23 10:00", p, 200, 1, "2.00", "100.00", "1.20")
		s.refund("2026-12-23 10:05", o, i, 200, 30000, 24000)
		s.exec(`UPDATE sale_reversals SET kind = 'void' WHERE order_id = $1`, o)
		for _, c := range brief(s, advice.Day).Changes {
			if c.State == "worse" || c.State == "better" {
				t.Errorf("%+v", c)
			}
		}
		if f := s.facts(adviceNow.AddDate(0, 0, 1)); f.Recent.DiscountCents != 0 || f.Recent.NetCents != 40000 {
			t.Errorf("%+v", f.Recent)
		}
	})
	t.Run("a mistake refunded in full isn't a loss", func(t *testing.T) {
		s := newAdviceShop(t, pool, "r-tv@example.test")
		tv := s.product("TV", "500.00", "300.00", 5, "2026-01-05 09:00")
		o, i := s.sale("2026-12-15 10:00", tv, 1, 1, "5.00", "0", "300.00")
		s.refund("2026-12-16 10:00", o, i, 1, 500, 30000)
		if it := kinds(s)["sold-below-cost"]; it.Kind != "" {
			t.Errorf("%+v", it)
		}
		// Refunded but thrown away, it did cost the owner.
		o, i = s.sale("2026-12-15 11:00", tv, 1, 1, "5.00", "0", "300.00")
		s.refund("2026-12-16 11:00", o, i, 1, 500, 0)
		s.exec(`UPDATE sale_reversal_items SET restocked = false WHERE item_id = $1`, i)
		if it := kinds(s)["sold-below-cost"]; it.BenefitCents != 29500 {
			t.Errorf("%+v", it)
		}
	})
	t.Run("an open order is demand", func(t *testing.T) {
		s := newAdviceShop(t, pool, "r-desk@example.test")
		desk := s.product("Desk", "200.00", "100.00", 3, "2026-01-05 09:00")
		open(s, "2026-12-22 10:00", desk, 9, "200.00", "counter", "")
		got := kinds(s)
		if got["not-selling"].Kind != "" || got["reorder"].Kind == "" {
			t.Errorf("%+v", got)
		}
	})
	t.Run("orders waiting to be collected", func(t *testing.T) {
		s := newAdviceShop(t, pool, "r-pickup@example.test")
		p := s.product("Cake", "90.00", "1.20", 50, "2026-01-05 09:00")
		for _, d := range []string{"2026-12-02", "2026-12-09", "2026-12-16"} {
			s.sale(d+" 10:00", p, 1, 1, "90.00", "0", "1.20")
		}
		open(s, "2026-12-23 10:00", p, 1, "90.00", "online_pickup", "ready")
		b := brief(s, advice.Day)
		if c := b.Changes[0]; c.Now != "$90.00" || c.State != "steady" || c.Note != "Includes $90.00 ordered and not handed over yet." {
			t.Errorf("%+v", c)
		}
		if b.Tomorrow.PickupsOpen != 0 {
			t.Error("a ready order is asked to be got ready")
		}
		open(s, "2026-12-23 11:00", p, 1, "90.00", "online_pickup", "accepted")
		if got := brief(s, advice.Day).Tomorrow.PickupsOpen; got != 1 {
			t.Errorf("%d to get ready", got)
		}
	})
	t.Run("a shop nine days old has no week before", func(t *testing.T) {
		s := newAdviceShop(t, pool, "r-young@example.test")
		p := s.product("Cola", "2.00", "1.20", 500, "2026-12-14 09:00")
		for d := 14; d <= 22; d++ {
			s.sale(fmt.Sprintf("2026-12-%d 12:00", d), p, 25, 1, "2.00", "0", "1.20")
		}
		if c := brief(s, advice.Week).Changes[0]; c.Usual != "" || c.State != "" {
			t.Errorf("%+v", c)
		}
	})
	t.Run("a forgotten clock-out", func(t *testing.T) {
		s := newAdviceShop(t, pool, "r-clock@example.test")
		staff := s.id(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email) VALUES ($1, 'A', 'B', 'x', 'x@example.test') RETURNING id`, s.ws)
		s.exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, '2026-12-16 15:00Z', '2026-12-16 23:00Z'), ($1, '2026-12-17 15:00Z', '2026-12-22 15:00Z')`, staff)
		b := brief(s, advice.Week)
		if c := b.Changes[len(b.Changes)-1]; c.Now != "8.0" || c.Note == "" {
			t.Errorf("%+v", c)
		}
	})
}

// Records from the re-review of #1561: 30 sold this period while 24 sold
// before it came back. The pace is 30 in four weeks, not 6.
func TestAdvicePaceKeepsOlderReturnsOut(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "pace@example.test")
	lamp := s.product("Lamp", "20.00", "12.00", 8, "2026-01-05 09:00")
	o, i := s.sale("2026-11-10 10:00", lamp, 24, 1, "20.00", "0", "12.00")
	s.sale("2026-12-10 10:00", lamp, 30, 1, "20.00", "0", "12.00")
	s.refund("2026-12-11 10:00", o, i, 24, 48000, 28800)
	kinds := func() map[string]advice.Item {
		out := map[string]advice.Item{}
		for _, it := range advice.Recommend(s.facts(adviceNow)) {
			out[it.Kind] = it
		}
		return out
	}
	it := kinds()["reorder"]
	if !strings.Contains(it.Why, "7.5 a week") {
		t.Errorf("8 left, about a week's worth: %+v", it)
	}
	s.exec(`UPDATE products SET stock_quantity = 40 WHERE id = $1`, lamp)
	if it := kinds()["too-much-stock"]; it.Kind != "" {
		t.Errorf("five weeks of stock: %q %q", it.Title, it.Why)
	}
	// Two of this period's own sales come back: those are not demand.
	o, i = s.sale("2026-12-12 10:00", lamp, 2, 1, "20.00", "0", "12.00")
	s.refund("2026-12-13 10:00", o, i, 2, 4000, 2400)
	s.exec(`UPDATE products SET stock_quantity = 8 WHERE id = $1`, lamp)
	it = kinds()["reorder"]
	figures := fmt.Sprint(it.Figures)
	if !strings.Contains(it.Why, "7.5 a week") || !strings.Contains(figures, "32 units, 2 units came back") {
		t.Errorf("own returns: %q %s", it.Why, figures)
	}
}

// Records from the re-review of #1561: ten TVs rung up at $5.00 and nine
// refunded back onto the shelf. One stayed sold, so $295.00 was lost.
func TestAdvicePartRefundTakesRestockedUnitsOff(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "part@example.test")
	tv := s.product("TV", "500.00", "300.00", 5, "2026-01-05 09:00")
	o, i := s.sale("2026-12-15 10:00", tv, 10, 1, "5.00", "0", "300.00")
	s.refund("2026-12-16 10:00", o, i, 9, 4500, 270000)
	loss := func() (advice.Item, advice.Sales) {
		f := s.facts(adviceNow)
		for _, it := range advice.Recommend(f) {
			if it.Kind == "sold-below-cost" {
				return it, f.Products[0].Recent
			}
		}
		return advice.Item{}, f.Products[0].Recent
	}
	it, got := loss()
	if it.BenefitCents != 29500 || got.KeptUnits != 1 || got.KeptNetCents != 500 || got.KeptCostCents != 30000 {
		t.Errorf("lost %d on %+v", it.BenefitCents, got)
	}
	// A damaged return gives the money back but not the goods: that unit
	// stays on the line.
	s.exec(`UPDATE sale_reversal_items SET restocked = false, cost_cents = 0 WHERE item_id = $1`, i)
	if it, got = loss(); it.BenefitCents != 295000 || got.KeptUnits != 10 {
		t.Errorf("damaged: lost %d on %+v", it.BenefitCents, got)
	}
}

// Records from the re-review of #1561: one $500 order every day, each handed
// over five days later. Nothing is worse than it was, over 7 days or 4 weeks.
func TestBriefWeeksCountOrdersNotHandedOver(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "weeks@example.test")
	sofa := s.product("Sofa", "500.00", "300.00", 500, "2026-01-05 09:00")
	for d := 1; d <= 60; d++ {
		o, _ := s.sale(time.Date(2026, 12, 23-d, 10, 0, 0, 0, time.UTC).Format("2006-01-02 15:04"), sofa, 1, 1, "500.00", "0", "300.00")
		if d <= 5 {
			s.exec(`UPDATE orders SET status = 'open' WHERE id = $1`, o)
		}
	}
	repo := NewAdviceRepository(pool)
	for span, total := range map[advice.Span]string{advice.Week: "$3,500.00", advice.Month: "$14,000.00"} {
		b, err := repo.Brief(context.Background(), s.ws, s.owner, adviceNow, span)
		if err != nil {
			t.Fatal(err)
		}
		c := b.Changes[0]
		if c.Now != total || c.Usual != total || c.State != "steady" || c.Note != "Includes $2,500.00 ordered and not handed over yet." {
			t.Errorf("%s: %+v", span, c)
		}
		for _, c := range b.Changes {
			if c.State == "worse" || c.State == "better" {
				t.Errorf("%s: %+v", span, c)
			}
		}
	}
	// The recommendations still judge the business on sales handed over.
	if got := s.facts(adviceNow).Recent; got.NetCents != 23*50000 || got.Orders != 23 {
		t.Errorf("advice facts: %+v", got)
	}
}

// A product nobody has counted (#1650) shows 0, which is a blank and not an
// empty shelf: no advice may rest on it.
func TestAdviceLeavesOutProductsNobodyCounted(t *testing.T) {
	pool := advicePool(t)
	s := newAdviceShop(t, pool, "uncounted@example.test")
	blank := s.product("Blank", "20.00", "12.00", 0, "2026-01-05 09:00")
	s.exec(`UPDATE products SET reorder_level = 5 WHERE id = $1`, blank)
	// Sales with no stock movement, as sales from before movements were kept.
	old := s.product("Old", "20.00", "12.00", 0, "2026-01-05 09:00")
	s.sale("2026-12-10 10:00", old, 30, 1, "20.00", "0", "12.00")
	// Someone counted this one and found none.
	empty := s.product("Empty", "20.00", "12.00", 0, "2026-01-05 09:00")
	s.sale("2026-12-10 11:00", empty, 30, 1, "20.00", "0", "12.00")
	count := s.id(`INSERT INTO stock_counts (workspace_id, status, note, created_email, posted_email, posted_at)
		VALUES ($1, 'posted', 'x', 'x', 'x', NOW()) RETURNING id`, s.ws)
	s.exec(`INSERT INTO stock_count_lines (count_id, product_id, expected, counted, applied_change) VALUES ($1, $2, 0, 0, 0)`, count, empty)
	other := newAdviceShop(t, pool, "uncounted-b@example.test")
	for i := 0; i < 3; i++ {
		other.product("Theirs", "2.00", "1.20", 0, "2026-01-05 09:00")
	}

	f := s.facts(adviceNow)
	if f.NotCounted != 2 {
		t.Errorf("%d not counted, want 2", f.NotCounted)
	}
	soldOut := false
	for _, it := range advice.Recommend(f) {
		if it.Ref == blank || it.Ref == old {
			t.Errorf("advice on stock nobody counted: %s: %q %q", it.Kind, it.Title, it.Why)
		}
		soldOut = soldOut || (it.Ref == empty && it.Kind == "sold-out")
	}
	if !soldOut {
		t.Error("a counted, empty shelf isn't reported")
	}
}
