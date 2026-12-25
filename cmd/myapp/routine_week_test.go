package main

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestRoutineWeek(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_week")
	s.owner.Workspace.TimeZone = "America/Chicago"
	ws, date := s.owner.Workspace.ID, func(d time.Time) string { return d.Format(time.DateOnly) }

	p := words(s.get(s.owner, "/routines/week"))
	if !strings.Contains(p, "No routines are running yet") || strings.Contains(p, "$0.00") || strings.Contains(p, "Better") {
		t.Errorf("an empty week: %s", p)
	}

	product := s.shop(ws)
	first := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for i := range 28 {
		s.day(ws, s.cookID, product, date(first.AddDate(0, 0, i)), 100, 8, 2)
	}
	s.day(ws, s.cookID, product, "2026-09-01", 100, 8, 0) // not new to ringing up sales
	s.open()
	for i := range 7 {
		s.day(ws, s.cookID, product, date(time.Date(2026, 12, 24+i, 0, 0, 0, 0, time.UTC)), 90, 10, 2)
	}
	// A repair from a round, a missed law check, a missed tip and a bad reading.
	s.exec(`INSERT INTO tasks (workspace_id, title, status, created_at) VALUES ($1, 'Fix: walk-in door', 'todo', '2026-12-26 18:00Z')`, ws)
	round := `INSERT INTO routine_rounds (workspace_id, routine_id, title, category, department, role, priority, steps, proof, approval, done_by_name, basis, occurs_at, due_at, status, done_at, out_of_range, task_id)
		SELECT $1, (SELECT min(id) FROM routines WHERE workspace_id = $1), $2, 'store', 'store', 'Cashier', 'medium', '[]', '[]', false, 'Kitchen staff Test', $3, $4::timestamptz, $4::timestamptz, $5, $6::timestamptz, $7, (SELECT id FROM tasks WHERE title = $8)`
	s.exec(round, ws, "Tank alarm check", "law", "2026-12-25 18:00Z", "missed", nil, false, "")
	s.exec(round, ws, "Tank alarm check", "law", "2026-12-26 18:00Z", "missed", nil, false, "")
	s.exec(round, ws, "Tank walkthrough", "law", "2026-12-24 18:00Z", "open", nil, false, "")
	s.exec(round, ws, "Tidy the shelf", "advice", "2026-12-26 18:01Z", "missed", nil, false, "")
	s.exec(round, ws, "Walk-in temperature", "law", "2026-12-26 18:02Z", "done", "2026-12-26 18:00Z", true, "Fix: walk-in door")

	s.at("2026-12-30 12:00") // six full days: not yet
	if p = words(s.get(s.owner, "/routines/week")); !strings.Contains(p, "once seven full days have passed") || strings.Contains(p, "What it took") {
		t.Errorf("compared too soon: %s", p)
	}
	s.at("2026-12-31 08:00")
	p = words(s.get(s.owner, "/routines/week"))
	for _, want := range []string{
		"Dec 24 to Dec 30, 2026", "Nov 25 to Dec 22, 2026",
		"No measured improvement this week", "Worse Sales a day, without tax $10.00 less",
		"14.0 hours more a week Before: 56.0. This week: 70.0", "no hourly wage on the staff list",
		"Repairs still open (1) Fix: walk-in door Asked for on Dec 26", "Overdue, and needed for a rule or for safety Tank walkthrough 1 time", "Tank alarm check 2 times", "Outside a limit Walk-in temperature 1 time",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the week lacks %q: %s", want, p)
		}
	}
	if strings.Contains(p, "Tidy the shelf") || strings.Contains(p, "Kitchen staff Test") {
		t.Errorf("advice is a problem, or somebody is named: %s", p)
	}
	s.exec(`UPDATE staff SET wage = 12.5, payment_frequency = 'hourly' WHERE id = $1`, s.cookID)
	if p = words(s.get(s.owner, "/routines/week")); !strings.Contains(p, "$175.00 more a week Before: $700.00. This week: $875.00") {
		t.Errorf("pay: %s", p)
	}

	// Another business sees none of it, and staff cannot open it.
	if q := words(s.get(s.stranger, "/routines/week")); strings.Contains(q, "walk-in") || strings.Contains(q, "$") {
		t.Errorf("another business: %s", q)
	}
	if q := s.get(s.cook, "/routines/week"); strings.Contains(q, "Your week") {
		t.Error("staff can open it")
	}
}

func TestCrewFromSchedule(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_crew")
	s.owner.Workspace.TimeZone = "America/Chicago"
	ws := s.owner.Workspace.ID
	s.open() // shifts at 6, 14 and 22; two people at night
	loc, _ := time.LoadLocation("America/Chicago")
	shift := func(staff, day, from, hours int, published bool) {
		start := time.Date(2026, 12, day, from, 0, 0, 0, loc)
		s.exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at) VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)`, ws, staff, start, start.Add(time.Duration(hours)*time.Hour), published)
	}
	if p := words(s.get(s.owner, "/routines/workload")); strings.Contains(p, "published schedule for the coming week") {
		t.Errorf("no schedule, yet a crew: %s", p)
	}
	for d := 24; d <= 26; d++ {
		shift(s.cashierID, d, 22, 8, true)
		shift(s.cookID, d, 22, 8, d != 25) // a draft shift is not a promise
		shift(s.cookID, d, 6, 3, true)     // under half the shift: not on it
	}
	p := words(s.get(s.owner, "/routines/workload"))
	for _, want := range []string{"published schedule for the coming week", "Friday, December 25, 10:00 PM to 6:00 AM: one person", "22:00 to 06:00, as on Fri, Dec 25", "Nobody works this shift in your numbers"} {
		if !strings.Contains(p, want) {
			t.Errorf("crew lacks %q: %s", want, p)
		}
	}
	// Typed numbers win, and the warning stays.
	p = words(s.get(s.owner, "/routines/workload?plan=1&c0=3&c1=3&c2=3"))
	if strings.Contains(p, "as on Fri") || !strings.Contains(p, "Friday, December 25, 10:00 PM to 6:00 AM: one person") {
		t.Errorf("typed crew: %s", p)
	}
	if q := words(s.get(s.stranger, "/routines/workload")); strings.Contains(q, "one person") {
		t.Errorf("another business: %s", q)
	}
}

func TestOwnRoutinesTravel(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_own")
	s.open()
	sheet := "title,category,role,location,how_often,due_minutes,steps,proof,approval\n" +
		"Check the ice machine,store,Cashier,Back room,daily at 09:00,60,\"- Look, then wipe | Write it down\",temperature:Bin:-:32 | photo:Clean bin,yes\n"
	if rec := s.upload(s.owner, "/routines/import", "file", []byte(sheet), nil); rec.Header().Get("Location") == "" {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	file := s.get(s.owner, "/routines/own.csv")
	if n := strings.Count(strings.TrimSpace(file), "\n"); n != 1 {
		t.Fatalf("want one routine of their own, without the library: %s", file)
	}
	s.stranger.Role = domain.RoleOwner
	if q := s.get(s.stranger, "/routines/own.csv"); strings.Contains(q, "ice machine") {
		t.Fatal("another business's routines")
	}
	if rec := s.upload(s.stranger, "/routines/import", "file", []byte(file), nil); rec.Header().Get("Location") == "" {
		t.Fatalf("import at the second store: %d %s", rec.Code, rec.Body)
	}
	same := `SELECT count(*) FROM routines a JOIN routines b USING (key, title, category, department, role, location, priority, cadence, due_minutes, steps, proof, approval) WHERE a.workspace_id = $1 AND b.workspace_id = $2 AND b.status = 'draft'`
	if s.count(same, s.owner.Workspace.ID, s.stranger.Workspace.ID) != 1 {
		t.Errorf("it changed on the way: %s", file)
	}
	if strings.Contains(s.get(s.cook, "/routines/own.csv"), "ice machine") {
		t.Error("staff can download it")
	}
}

// Two people who are never there together are each alone (#1460 review).
func TestNightCover(t *testing.T) {
	s := newStation(t, "aumkeeper_routine_nights")
	s.owner.Workspace.TimeZone = "America/Chicago"
	ws := s.owner.Workspace.ID
	s.open()
	third := s.count(`INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status) VALUES ($1, 'T', 'T', 't@example.com', 'Cashier', 'active') RETURNING id`, ws)
	loc, _ := time.LoadLocation("America/Chicago")
	type sh struct {
		who, day     int
		from, length float64
	}
	a, b := s.cashierID, s.cookID
	for _, c := range []struct {
		name  string
		times string // shift starts
		list  []sh
		want  []string
	}{
		{"together", "06:00, 14:00, 22:00", []sh{{a, 23, 22, 8}, {b, 23, 22, 8}, {a, 24, 22, 8}, {b, 24, 22, 8}}, []string{"Enough people are on the schedule for each night checked. Checked 2 nights, 10:00 PM to 6:00 AM, the last starting Thursday, December 24"}},
		{"half each", "06:00, 14:00, 22:00", []sh{{a, 24, 22, 4}, {b, 24, 26, 4}}, []string{"Thursday, December 24, 10:00 PM to 6:00 AM: one person"}},
		{"alone after 2", "06:00, 14:00, 22:00", []sh{{a, 24, 22, 8}, {b, 24, 22, 4}}, []string{"Friday, December 25, 2:00 AM to 6:00 AM: one person"}},
		{"long nights", "06:00, 18:00", []sh{{a, 24, 18, 12}, {b, 24, 18, 6}}, []string{"Friday, December 25, 12:00 AM to 6:00 AM: one person"}},
		{"relay", "06:00, 14:00, 22:00", []sh{{a, 24, 22, 3}, {b, 24, 25, 3}, {third, 24, 28, 2}}, []string{"10:00 PM to 6:00 AM: one person"}},
		{"nobody at the edges", "06:00, 14:00, 22:00", []sh{{a, 24, 23.5, 3.5}}, []string{"10:00 PM to 11:30 PM: nobody"}},
		{"tonight", "06:00, 14:00, 22:00", []sh{{a, 23, 22, 8}}, []string{"Wednesday, December 23, 10:00 PM to 6:00 AM: one person"}},
		{"one long shift", "06:00", []sh{{a, 24, 22, 8}}, []string{"Thursday, December 24, 10:00 PM to 6:00 AM: one person"}},
		{"a night left out", "06:00, 14:00, 22:00", []sh{{a, 24, 22, 8}, {b, 24, 22, 8}, {a, 26, 22, 8}}, []string{"Friday, December 25, 10:00 PM to 6:00 AM: nobody", "Saturday, December 26, 10:00 PM to 6:00 AM: one person"}},
		{"only a day shift", "06:00, 14:00, 22:00", []sh{{a, 23, 14, 8}}, []string{"Wednesday, December 23, 10:00 PM to 6:00 AM: nobody"}},
		{"a day shift at the end", "06:00, 14:00, 22:00", []sh{{a, 23, 22, 8}, {b, 23, 22, 8}, {a, 24, 14, 8}}, []string{"Thursday, December 24, 10:00 PM to 6:00 AM: nobody"}},
		{"ninth night", "06:00, 14:00, 22:00", []sh{{a, 31, 22, 8}}, []string{"Thursday, December 31, 10:00 PM to 6:00 AM: one person"}},
		{"shifts from midnight", "00:00, 08:00, 16:00", []sh{{a, 23, 16, 8}, {a, 24, 0, 8}, {b, 24, 0, 8}}, []string{"Wednesday, December 23, 10:00 PM to 12:00 AM: one person"}},
		{"shifts from 3", "03:00, 11:00, 19:00", []sh{{a, 23, 19, 8}, {a, 24, 3, 8}, {b, 24, 3, 8}}, []string{"Wednesday, December 23, 10:00 PM to 3:00 AM: one person"}},
		{"a long night shift", "09:00, 21:00", []sh{{a, 23, 21, 12}, {b, 23, 21, 9}}, []string{"Thursday, December 24, 6:00 AM to 8:00 AM: one person"}},
		{"midnight store, whole", "00:00, 08:00, 16:00", []sh{{a, 23, 16, 8}, {b, 23, 16, 8}, {a, 24, 0, 8}, {b, 24, 0, 8}}, []string{"Enough people are on the schedule for each night checked. Checked 1 night, 10:00 PM to 8:00 AM"}},
		{"two shifts", "06:00, 14:00", []sh{{a, 23, 14, 16}, {b, 23, 18, 12}}, []string{"Enough people are on the schedule for each night checked. Checked 1 night, 6:00 PM to 6:00 AM"}},
		{"two gaps", "06:00, 14:00, 22:00", []sh{{a, 23, 22, 6}, {b, 23, 23, 5}, {a, 23, 29, 1}, {b, 23, 29, 1}}, []string{"Thursday, December 24, 4:00 AM to 5:00 AM: nobody, and too few at other times that night"}},
		{"nothing published", "06:00, 14:00, 22:00", nil, []string{"Nothing is published on the schedule"}},
	} {
		s.exec(`DELETE FROM shifts`)
		s.post(s.owner, "/routines/settings", url.Values{"shifts": {c.times}, "open": {"10:00"}, "close": {"22:00"}})
		for _, x := range c.list {
			start := time.Date(2026, 12, x.day, 0, 0, 0, 0, loc).Add(time.Duration(x.from * float64(time.Hour)))
			s.exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at) VALUES ($1, $2, $3, $4, now())`, ws, x.who, start, start.Add(time.Duration(x.length*float64(time.Hour))))
		}
		p := words(s.get(s.owner, "/routines/workload"))
		for _, w := range c.want {
			if !strings.Contains(p, w) {
				t.Errorf("%s: lacks %q: %.900s", c.name, w, p)
			}
			if len(c.want) > 0 && !strings.HasPrefix(w, "Enough") && strings.Contains(p, "Enough people") {
				t.Errorf("%s: says there are enough", c.name)
			}
			if gap := strings.Contains(w, "M: "); gap && !strings.Contains(words(s.get(s.owner, "/routines")), w) {
				t.Errorf("%s: the Routines page is silent", c.name)
			}
		}
	}
	// Closed at night, but somebody is scheduled.
	s.post(s.owner, "/routines/site", url.Values{"place": {"us-la"}, "night": {"night_closed"}, "has": {"fuel"}})
	s.exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at) VALUES ($1, $2, '2026-12-26 04:00Z', '2026-12-26 12:00Z', now())`, ws, a)
	if p := words(s.get(s.owner, "/routines/workload")); !strings.Contains(p, "someone at 3 AM on Saturday, December 26") {
		t.Errorf("closed at night: %.700s", p)
	}
	// Before the owner says who works at night, the page asks.
	if p := words(s.get(s.stranger, "/routines/workload")); !strings.Contains(p, "Say who works at night") {
		t.Errorf("silent without an answer: %.600s", p)
	}
}
