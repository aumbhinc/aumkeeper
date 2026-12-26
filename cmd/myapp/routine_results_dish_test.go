package main

import (
	"strings"
	"testing"
	"time"
)

// between is the part of a page from one phrase up to the next.
func between(page, from, to string) string {
	i := strings.Index(page, from)
	if i < 0 {
		return ""
	}
	page = page[i:]
	if j := strings.Index(page[len(from):], to); j >= 0 {
		return page[:len(from)+j]
	}
	return page
}

// A restaurant's dishes made to order (#1158) carry the owner's own
// estimate of their food cost. The before-and-after report and "Your week"
// show the gross profit built on it as incomplete and never call it better
// or worse, and the Costs check says the costs are estimates (founder
// rule, 25 Dec 2026: a dish's margin without recipe costing is incomplete).
func TestRoutineResultsDishEstimates(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_dish")
	s.owner.Workspace.TimeZone = "America/Chicago"
	ws := s.owner.Workspace.ID
	dish := s.shop(ws)
	s.exec(`UPDATE products SET track_stock = FALSE WHERE id = $1`, dish)
	estimates := func() { s.exec(`UPDATE order_items SET stock_tracked = FALSE WHERE product_id = $1`, dish) }

	// Four weeks at $100 a day, each dish costed at the owner's $40.
	first := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for i := range 28 {
		s.day(ws, s.cookID, dish, first.AddDate(0, 0, i).Format(time.DateOnly), 100, 10, 0)
	}
	s.day(ws, s.cookID, dish, "2026-09-01", 100, 10, 0) // not new to ringing up sales
	estimates()
	const note = "Incomplete: includes your own cost estimates for dishes, not what they cost to make."
	p := words(s.get(s.owner, "/routines/results"))
	for _, want := range []string{"$60.00 " + note, "dishes use your own cost estimates, so gross profit is incomplete"} {
		if !strings.Contains(p, want) {
			t.Errorf("baseline lacks %q: %s", want, p)
		}
	}
	if strings.Contains(p, "Every item sold has a cost.") {
		t.Errorf("the Costs check passes estimates off as costs: %s", p)
	}

	// A week at $120 a day: sales are judged, gross profit is not.
	s.open()
	for i := range 7 {
		s.day(ws, s.cookID, dish, time.Date(2026, 12, 24+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), 120, 10, 0)
	}
	estimates()
	s.at("2026-12-31 00:01")
	p = words(s.get(s.owner, "/routines/results"))
	if !strings.Contains(p, "Sales a day, without tax Before $100.00 Now $120.00 $20.00 more Better") {
		t.Errorf("sales are not judged, so this test proves nothing: %s", p)
	}
	row := between(p, "Gross profit a day", "Waste a day")
	if !strings.Contains(row, "$60.00 Now $80.00 "+note+" $20.00 more") || strings.Contains(row, "Better") || strings.Contains(row, "Worse") {
		t.Errorf("gross profit on estimates: %q", row)
	}

	s.at("2026-12-31 08:00")
	p = words(s.get(s.owner, "/routines/week"))
	better := between(p, "Better ", "What it took")
	if !strings.Contains(better, "Sales a day") || strings.Contains(better, "Gross profit") {
		t.Errorf("the week calls gross profit on estimates better: %q", better)
	}
	if row := between(p, "Gross profit a day", "Sales for each hour"); !strings.Contains(row, "This week: $80.00. "+note) {
		t.Errorf("the week's gross profit is not marked incomplete: %q (%s)", row, p)
	}
}
