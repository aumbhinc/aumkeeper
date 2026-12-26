package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

var tags = regexp.MustCompile(`<[^>]*>|\s+`)

// words is a page as read: no markup, single spaces.
func words(page string) string {
	if i := strings.Index(page, "<main"); i >= 0 {
		page = page[i:]
	}
	return strings.Join(strings.Fields(tags.ReplaceAllString(page, " ")), " ")
}

// day records one business day: an order, hours worked and a loss.
func (s *station) day(ws, staff, product int, date string, sales, hours float64, lost int) {
	s.t.Helper()
	loc, _ := time.LoadLocation("America/Chicago")
	noon, err := time.ParseInLocation("2006-01-02 15:04", date+" 12:00", loc)
	if err != nil {
		s.t.Fatal(err)
	}
	s.exec(`WITH o AS (INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, tax, total, status)
		SELECT $1, c.id, (SELECT COALESCE(max(number), 0) + 1 FROM orders WHERE workspace_id = $1), $2::date, $3::numeric, 5, $3::numeric + 5, 'fulfilled'
		FROM customers c WHERE c.workspace_id = $1 LIMIT 1 RETURNING id)
		INSERT INTO order_items (order_id, product_id, sku, name, unit_cost_snapshot, quantity, unit_price, line_total) SELECT id, $4, 'M1', 'Milk', 40, 1, $3::numeric, $3::numeric FROM o`, ws, date, sales, product)
	s.exec(`INSERT INTO time_entries (staff_id, clock_in, clock_out) VALUES ($1, $2, $3)`, staff, noon, noon.Add(time.Duration(hours*float64(time.Hour))))
	if lost > 0 {
		s.exec(`INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at) VALUES ($1, $2, $3, 50, $4, $5)`, ws, product, -lost, domain.StockDamaged, noon)
	}
}

func (s *station) shop(ws int) (product int) {
	s.t.Helper()
	s.exec(`INSERT INTO customers (workspace_id) VALUES ($1)`, ws)
	return s.count(`INSERT INTO products (workspace_id, name, sku, price, cost, stock_quantity) VALUES ($1, 'Milk', 'M1', 4, 2, 50) RETURNING id`, ws)
}

func TestRoutineResults(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_results")
	s.owner.Workspace.TimeZone = "America/Chicago" // as signing in reads it
	ws := s.owner.Workspace.ID

	// Nothing recorded: every figure says why instead of showing zero.
	p := words(s.get(s.owner, "/routines/results"))
	for _, want := range []string{"No routines are running yet", "Nov 25, 2026 to Dec 22, 2026", "Sales on only 0 of 28 days", "rarely means nothing was wasted", "Not recorded in AumKeeper"} {
		if !strings.Contains(p, want) {
			t.Errorf("empty baseline lacks %q: %s", want, p)
		}
	}
	if strings.Contains(p, "$0.00") {
		t.Errorf("an unknown figure is shown as zero: %s", p)
	}

	// Four weeks at $100 a day with 10 hours, then the owner turns it on.
	product := s.shop(ws)
	first := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for i := range 28 {
		s.day(ws, s.cookID, product, first.AddDate(0, 0, i).Format(time.DateOnly), 100, 10, 2)
	}
	s.open()
	started := s.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND approved_at IS NOT NULL`, ws)
	if started == 0 {
		t.Fatal("nothing was approved")
	}
	p = words(s.get(s.owner, "/routines/results"))
	for _, want := range []string{"started on Dec 23, 2026", "from Nov 25, 2026 to Dec 22, 2026", "appears on Dec 31, 2026", "$100.00", "$4.00", "$10.00", "Recorded on 28 of 28 days"} {
		if !strings.Contains(p, want) {
			t.Errorf("baseline lacks %q: %s", want, p)
		}
	}

	// The day before a full week: still no comparison. The start day counts
	// on neither side, however big.
	s.day(ws, s.cookID, product, "2026-12-23", 9999, 10, 0)
	for i := range 7 {
		s.day(ws, s.cookID, product, time.Date(2026, 12, 24+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), 120, 8, 3)
	}
	s.at("2026-12-30 23:59")
	if p = words(s.get(s.owner, "/routines/results")); strings.Contains(p, "What changed") {
		t.Errorf("compared before a full week: %s", p)
	}
	s.at("2026-12-31 00:01")
	p = words(s.get(s.owner, "/routines/results"))
	for _, want := range []string{"Now is Dec 24, 2026 to Dec 30, 2026", "covers 7 days so far", "$120.00", "$20.00 more", "$15.00", "$5.00 more", "$2.00 more", "2.0 less"} {
		if !strings.Contains(p, want) {
			t.Errorf("comparison lacks %q: %s", want, p)
		}
	}
	if strings.Contains(p, "$2.00 more Worse") || strings.Contains(p, "9,999") {
		t.Errorf("waste is judged, or the first day is counted: %s", p)
	}
	// It names nobody.
	if strings.Contains(p, "Kitchen staff Test") {
		t.Errorf("the page names a person: %s", p)
	}

	// A bill in the books must not turn into a profit figure (#1428 review).
	if !strings.Contains(p, "Net profit is not here") {
		t.Errorf("no word on net profit: %s", p)
	}
	// The first sale came with the baseline: growth is not called better.
	if strings.Contains(p, "more Better") || !strings.Contains(p, "not called better or worse") {
		t.Errorf("starting to ring up sales looks like growth: %s", p)
	}
	// A cancelled order is no sale, however old.
	s.exec(`INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, total, status) SELECT $1, id, 9001, '2025-01-01', 10, 10, 'cancelled' FROM customers WHERE workspace_id = $1 LIMIT 1`, ws)
	if q := words(s.get(s.owner, "/routines/results")); strings.Contains(q, "more Better") {
		t.Errorf("a cancelled order hides that sales are new: %s", q)
	}
	s.day(ws, s.cookID, product, "2026-09-01", 100, 8, 0)
	p = words(s.get(s.owner, "/routines/results"))
	for _, want := range []string{"$20.00 more Better", "$5.00 more Better"} {
		if !strings.Contains(p, want) {
			t.Errorf("comparison lacks %q: %s", want, p)
		}
	}

	// 996 of 1,000 is not 100%.
	s.exec(`INSERT INTO routine_rounds (workspace_id, routine_id, title, category, department, role, priority, steps, proof, approval, basis, occurs_at, due_at, status, done_at, done_by_name)
		SELECT $1, (SELECT min(id) FROM routines WHERE workspace_id = $1), 'Law', 'store', 'store', 'Cashier', 'medium', '[]', '[]', false, 'law', t, t, CASE WHEN n <= 996 THEN 'done' ELSE 'missed' END, CASE WHEN n <= 996 THEN t END, 'x'
		FROM (SELECT n, '2026-12-25 12:00Z'::timestamptz + n * interval '1 minute' AS t FROM generate_series(1, 1000) n) x`, ws)
	if q := words(s.get(s.owner, "/routines/results")); !strings.Contains(q, "99% (996 of 1000)") || strings.Contains(q, "100%") {
		t.Errorf("missed checks are rounded away: %s", q)
	}
	// One forgotten clock-out takes the hours out, on that side only.
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, '2026-12-28 12:00Z')`, s.cashierID)
	if q := words(s.get(s.owner, "/routines/results")); strings.Count(q, "A shift runs over 16 hours") != 2 || strings.Contains(q, "$15.00") {
		t.Errorf("a forgotten clock-out counts as work: %s", q)
	}
	s.exec(`UPDATE time_entries SET clock_out = clock_in + interval '8 hours' WHERE clock_out IS NULL`)
	p = words(s.get(s.owner, "/routines/results"))

	// Another business's records change nothing here, and staff see none of it.
	other := s.stranger.Workspace.ID
	staff := s.count(`INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status) VALUES ($1, 'Z', 'Z', 'z@example.com', 'Cook', 'active') RETURNING id`, other)
	theirs := s.shop(other)
	for i := range 36 {
		s.day(other, staff, theirs, first.AddDate(0, 0, i).Format(time.DateOnly), 7777, 3, 9)
	}
	if q := words(s.get(s.owner, "/routines/results")); q != p {
		t.Errorf("another business's records changed the page:\n%s\n%s", p, q)
	}
	// The set was approved again: the weeks before already had routines.
	s.exec(`INSERT INTO routine_rounds (workspace_id, routine_id, title, category, department, role, priority, steps, proof, approval, basis, occurs_at, due_at, status)
		SELECT $1, (SELECT min(id) FROM routines WHERE workspace_id = $1), 'Old', 'store', 'store', 'Cashier', 'medium', '[]', '[]', false, 'advice', t, t, 'missed'
		FROM (SELECT '2026-12-05 12:00Z'::timestamptz + n * interval '1 minute' AS t FROM generate_series(1, 1) n) x`, ws)
	if q := words(s.get(s.owner, "/routines/results")); !strings.Contains(q, "Routines already ran in the weeks before") || strings.Contains(q, "more Better") {
		t.Errorf("a second approval looks like the start: %s", q)
	}
	// Everything removed: nothing runs, so nothing is compared.
	s.exec(`UPDATE routines SET status = 'removed' WHERE workspace_id = $1`, ws)
	if q := words(s.get(s.owner, "/routines/results")); !strings.Contains(q, "No routines are running yet") {
		t.Errorf("removed routines still count: %s", q)
	}
	if q := s.get(s.cook, "/routines/results"); strings.Contains(q, "Before and after") {
		t.Error("staff can open it")
	}
}

func TestRoutineGettingStarted(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_start")
	p := words(s.get(s.owner, "/routines"))
	if !strings.Contains(p, "Getting started") || strings.Contains(p, "Done") {
		t.Errorf("a new store: %s", p)
	}
	s.open()
	if p = words(s.get(s.owner, "/routines")); strings.Contains(p, "turn them on Only the owner") {
		t.Errorf("still asks to turn them on: %s", p)
	}
}
