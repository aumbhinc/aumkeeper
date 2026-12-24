package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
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
	for _, want := range []string{"Now is Dec 24, 2026 to Dec 30, 2026", "covers 7 days so far", "$120.00", "$20.00 more Better", "$15.00", "$5.00 more Better", "$2.00 more", "2.0 less"} {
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

	// Books: sales alone are not a profit; with a bill they are.
	account := func(code, name string, group int, side string) int64 {
		return int64(s.count(`INSERT INTO accounting_accounts (workspace_id, code, name, account_group, normal_side) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (workspace_id, code) DO UPDATE SET name = EXCLUDED.name RETURNING id`, ws, code, name, group, side))
	}
	cash, revenue, rent := account("T100", "Cash", 1, "debit"), account("T400", "Sales", 4, "credit"), account("T600", "Rent", 6, "debit")
	post := func(key, date string, debit, credit, cents int64) {
		t.Helper()
		d, _ := time.Parse(time.DateOnly, date)
		if _, err := accounting.Post(s.ctx, s.pool, accounting.Journal{WorkspaceID: int64(ws), Date: d, SourceKey: key,
			Lines: []accounting.Line{{AccountID: debit, DebitCents: cents}, {AccountID: credit, CreditCents: cents}}}); err != nil {
			t.Fatal(err)
		}
	}
	// A month at a time: rent on the 1st must not depend on the weeks shown.
	post("nov", "2026-11-20", cash, revenue, 280000)
	post("dec", "2026-12-25", cash, revenue, 84000)
	if p = words(s.get(s.owner, "/routines/results")); !strings.Contains(p, "November 2026: sales or bills are missing") || !strings.Contains(p, "Needs a whole calendar month since the start") {
		t.Errorf("sales alone shown as profit: %s", p)
	}
	post("nov-rent", "2026-11-01", rent, cash, 140000)
	s.at("2027-02-01 08:00")
	post("jan", "2027-01-31", cash, revenue, 300000)
	post("jan-rent", "2027-01-01", rent, cash, 150000)
	post("feb", "2027-02-01", rent, cash, 999900)
	if p = words(s.get(s.owner, "/routines/results")); !strings.Contains(p, "Before $1,400.00 in November 2026 Now $1,500.00 in January 2027 $100.00 more Better") {
		t.Errorf("profit in the books: %s", p)
	}
	// Four weeks with hardly any records: no figure, not a fall to nothing.
	if !strings.Contains(p, "Sales on only 0 of 28 days") {
		t.Errorf("thin weeks: %s", p)
	}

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
