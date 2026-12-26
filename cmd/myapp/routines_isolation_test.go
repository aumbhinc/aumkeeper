package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
)

// other is a second business with its own people, routines and rounds. Its
// texts carry the word ZEBRA, which business A must never see.
type other struct {
	owner, member          domain.Account
	ws, staff, routine     int
	draft, open, submitted int // a draft routine, and rounds
	done, repair           int // a finished round with a photo, and its open repair
	token                  string
}

func (s *station) second(t *testing.T) other {
	t.Helper()
	b := other{owner: s.stranger, ws: s.stranger.Workspace.ID, token: "zebra-token-0123456789"}
	b.member = b.owner
	b.member.Role = domain.RoleMember
	s.exec(`UPDATE workspaces SET name = 'ZEBRA', time_zone = 'America/Chicago' WHERE id = $1`, b.ws)
	one := func(q string, a ...any) int { t.Helper(); return s.count(q, a...) }
	b.staff = one(`INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status) VALUES ($1, 'ZEBRA', 'Person', 'zebra-staff@example.com', 'ZEBRA cook', 'active') RETURNING id`, b.ws)
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, b.staff, s.now.Add(-time.Hour))
	s.exec(`INSERT INTO routine_settings (workspace_id, shift_starts, kitchen_from, kitchen_to, jurisdictions, features, package) VALUES ($1, '{300}', 540, 600, '{us-la}', '{fuel}', 'restaurant')`, b.ws)
	add := func(key, cadence, status, basis string) int {
		return one(`INSERT INTO routines (workspace_id, key, title, category, department, role, priority, cadence, due_minutes, steps, proof, status, approved_at, made_until, basis, source, staff_id)
			VALUES ($1, $2, 'ZEBRA ' || $2, 'store', 'store', 'anyone on shift', 'critical', $3, 30, '["ZEBRA step"]', '[]', $4, CASE WHEN $4 <> 'draft' THEN $5::timestamptz END, CASE WHEN $4 <> 'draft' THEN $5::timestamptz END, $6, 'x', $7) RETURNING id`,
			b.ws, key, cadence, status, s.now, basis, b.staff)
	}
	b.routine = add("zebra-main", "daily at 03:00", "active", "advice")
	add("zebra-event", "on low_stock", "active", "advice")
	b.draft = add("zebra-draft", "daily at 04:00", "draft", "law")
	round := func(status string, ago time.Duration) int {
		return one(`INSERT INTO routine_rounds (workspace_id, routine_id, occurs_at, due_at, title, category, department, role, priority, steps, proof, approval, status, done_at, done_by_name, report)
			VALUES ($1, $2, $3::timestamptz, $3::timestamptz + interval '10 hours', 'ZEBRA round', 'store', 'store', 'anyone on shift', 'critical', '["ZEBRA step"]', '[]', true, $4,
			CASE WHEN $4 IN ('done', 'submitted') THEN $3::timestamptz END, CASE WHEN $4 IN ('done', 'submitted') THEN 'ZEBRA Person' ELSE '' END, 'ZEBRA report') RETURNING id`, b.ws, b.routine, s.now.Add(-ago), status)
	}
	b.open, b.submitted, b.done = round("open", time.Hour), round("submitted", 2*time.Hour), round("done", 3*time.Hour)
	s.exec(`INSERT INTO routine_photos (round_id, workspace_id, content_type, data) VALUES ($1, $2, 'image/png', 'ZEBRA')`, b.done, b.ws)
	b.repair = one(`INSERT INTO tasks (workspace_id, title, status) VALUES ($1, 'ZEBRA repair', 'todo') RETURNING id`, b.ws)
	s.exec(`UPDATE routine_rounds SET task_id = $2 WHERE id = $1`, b.done, b.repair)
	s.exec(`INSERT INTO routine_reports (workspace_id, token, round_id) VALUES ($1, $2, $3)`, b.ws, b.token, b.done)
	return b
}

// fingerprint changes when any row of a business's routines does.
func (s *station) fingerprint(ws int) string {
	s.t.Helper()
	var out string
	if err := s.pool.QueryRow(s.ctx, `SELECT concat_ws('|',
		(SELECT md5(string_agg(x::text, '' ORDER BY id)) FROM routines x WHERE workspace_id = $1),
		(SELECT md5(string_agg(x::text, '' ORDER BY id)) FROM routine_rounds x WHERE workspace_id = $1),
		(SELECT md5(string_agg(x::text, '' ORDER BY round_id)) FROM routine_photos x WHERE workspace_id = $1),
		(SELECT md5(string_agg(x::text, '' ORDER BY token)) FROM routine_reports x WHERE workspace_id = $1),
		(SELECT md5(x::text) FROM routine_settings x WHERE workspace_id = $1),
		(SELECT md5(string_agg(x::text, '' ORDER BY id)) FROM tasks x WHERE workspace_id = $1),
		(SELECT md5(string_agg(c::text, '' ORDER BY c.id)) FROM task_comments c JOIN tasks t ON t.id = c.task_id WHERE t.workspace_id = $1))`, ws).Scan(&out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// No page or button lets one business see or change another's routines,
// whoever is signed in, a PIN on a store device included.
func TestRoutineRoutesKeepBusinessesApart(t *testing.T) {
	s := newStation(t, "e2e_routines_apart")
	b := s.second(t)
	s.exec(`UPDATE routine_rounds SET reported_by = $2 WHERE id = $1`, b.open, s.cashier.User.ID)
	before := s.fingerprint(b.ws) // before A sets anything up
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))
	pin := domain.Account{User: domain.User{FullName: "Pin Person"}, Workspace: s.owner.Workspace, Role: domain.RoleMember, StoreStaffID: s.cashierID}
	// Someone who works for both, and reported B's round, is signed in to A.
	both := s.cashier
	edit := url.Values{"title": {"Taken"}, "role": {"anyone on shift"}, "priority": {"low"}, "how_often": {"daily at 05:00"}, "due_minutes": {"5"}, "steps": {"x"}, "sure": {"1"}}
	people := []struct {
		name string
		acct domain.Account
	}{{"owner", s.owner}, {"admin", s.admin}, {"staff", both}, {"PIN", pin}}
	routes := []struct {
		method, path string
		form         url.Values
	}{
		{"GET", fmt.Sprintf("/routines/%d/edit", b.routine), nil}, {"POST", fmt.Sprintf("/routines/%d/edit", b.routine), edit},
		{"POST", fmt.Sprintf("/routines/%d/status", b.routine), url.Values{"status": {"paused"}, "sure": {"1"}}},
		{"POST", fmt.Sprintf("/routines/%d/status", b.routine), url.Values{"status": {"removed"}, "sure": {"1"}}},
		{"POST", fmt.Sprintf("/routines/%d/status", b.draft), url.Values{"status": {"active"}, "sure": {"1"}}},
		{"GET", fmt.Sprintf("/rounds/%d", b.open), nil}, {"GET", fmt.Sprintf("/rounds/%d", b.done), nil},
		{"GET", fmt.Sprintf("/rounds/%d/photo", b.done), nil},
		{"POST", fmt.Sprintf("/rounds/%d/done", b.open), url.Values{"note": {"mine"}, "broken": {"door"}, "same_as": {fmt.Sprint(b.repair)}}},
		{"POST", fmt.Sprintf("/rounds/%d/check", b.submitted), url.Values{"ok": {"1"}}},
		{"POST", fmt.Sprintf("/rounds/%d/check", b.submitted), url.Values{"note": {"redo"}}},
		// These take no id: they must act on A alone.
		{"GET", "/routines", nil}, {"GET", "/routines/report?range=shift", nil}, {"GET", "/routines/report?range=day", nil},
		{"GET", "/routines/report?range=week", nil}, {"GET", "/routines/report?range=month", nil},
		{"GET", "/routines/workload?plan=1&c0=2&c1=2&c2=2", nil}, {"GET", "/myday", nil}, {"GET", "/routines/results", nil}, {"GET", "/routines/week", nil}, {"GET", "/routines/own.csv", nil},
		{"POST", "/routines/settings", url.Values{"shifts": {"05:00, 13:00, 21:00"}, "open": {"10:00"}, "close": {"01:00"}}},
		{"POST", "/routines/site", url.Values{"place": {"us-la"}, "night": {"night_one"}, "has": {"fuel", "tanks", "kitchen"}}},
		{"POST", "/routines/stage", url.Values{"package": {"restaurant"}}},
		{"POST", "/routines/approve", url.Values{"up_to": {"999999999"}}}, {"POST", "/routines/discard", nil},
		{"POST", "/routines/estimates", url.Values{"seen": {"x"}}},
		{"POST", "/rounds/report", url.Values{"event": {"low_stock"}, "what": {"milk"}, "token": {b.token}}},
	}
	for _, p := range people {
		// Something to approve, so approving is tested with work to do.
		rec := s.upload(p.acct, "/routines/import", "file", []byte("title,how_often,steps\nZeb "+p.name+",daily at 05:00,Do it\n"), nil)
		if rec.Code >= 500 || s.fingerprint(b.ws) != before {
			t.Fatalf("%s import: %d, or it changed another business", p.name, rec.Code)
		}
		for _, r := range routes {
			var rec *httptest.ResponseRecorder
			if r.method == "GET" {
				rec = s.serve(p.acct, httptest.NewRequest(http.MethodGet, r.path, nil))
			} else {
				if r.path == "/routines/approve" { // as the page would send it
					r.form = s.reviewed()
				}
				rec = s.post(p.acct, r.path, r.form)
			}
			t.Logf("%-5s %-4s %-32s %d %s", p.name, r.method, r.path, rec.Code, rec.Header().Get("Location"))
			if rec.Code >= 500 {
				t.Errorf("%s %s %s: %d", p.name, r.method, r.path, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "ZEBRA") {
				t.Errorf("%s %s %s shows another business's text", p.name, r.method, r.path)
			}
			if loc := rec.Header().Get("Location"); strings.HasPrefix(loc, "/rounds/") && loc == fmt.Sprintf("/rounds/%d", b.done) {
				t.Errorf("%s %s: another business's token led to its round", p.name, r.path)
			}
			if now := s.fingerprint(b.ws); now != before {
				t.Fatalf("%s %s %s changed another business", p.name, r.method, r.path)
			}
		}
	}

	// B's person cannot be put on A's routine.
	mine := s.count(`SELECT id FROM routines WHERE workspace_id = $1 AND key = 'coffee-fresh'`, s.owner.Workspace.ID)
	named := url.Values{"title": {"Coffee"}, "role": {"Cashier"}, "priority": {"medium"}, "how_often": {"daily at 05:00"}, "due_minutes": {"30"}, "steps": {"Do it"}, "sure": {"1"}, "staff": {fmt.Sprint(b.staff)}}
	if rec := s.post(s.owner, fmt.Sprintf("/routines/%d/edit", mine), named); rec.Code == http.StatusSeeOther {
		t.Error("another business's person was accepted")
	}
	if n := s.count(`SELECT count(*) FROM routines r JOIN staff x ON x.id = r.staff_id WHERE x.workspace_id <> r.workspace_id`); n != 0 {
		t.Errorf("%d routines name another business's person", n)
	}

	// B's repair cannot be named as the same problem on A's own round.
	s.post(s.owner, "/rounds/report", url.Values{"event": {"hazard"}, "token": {"own-token-0123456789"}})
	own := s.round("hazard")
	if rec := s.post(s.owner, fmt.Sprintf("/rounds/%d/done", own), url.Values{"proof0": {"wet floor"}, "broken": {"tap"}, "same_as": {fmt.Sprint(b.repair)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("finish: %d", rec.Code)
	}
	if n := s.count(`SELECT t.workspace_id FROM routine_rounds d JOIN tasks t ON t.id = d.task_id WHERE d.id = $1`, own); n != s.owner.Workspace.ID {
		t.Errorf("A's repair was filed in business %d", n)
	}
	if s.fingerprint(b.ws) != before {
		t.Error("A's repair touched another business")
	}

	// The other way round: B sees and changes nothing of A's.
	s.exec(`UPDATE routines SET title = 'GIRAFFE' WHERE id = $1`, mine)
	s.exec(`UPDATE routine_rounds SET title = 'GIRAFFE' WHERE id = $1`, own)
	was := s.fingerprint(s.owner.Workspace.ID)
	for _, path := range []string{fmt.Sprintf("/rounds/%d", own), fmt.Sprintf("/routines/%d/edit", mine)} {
		rec := s.serve(b.owner, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "GIRAFFE") {
			t.Errorf("B sees %s: %d", path, rec.Code)
		}
	}
	for _, status := range []string{"paused", "removed", "active"} {
		s.post(b.owner, fmt.Sprintf("/routines/%d/status", mine), url.Values{"status": {status}, "sure": {"1"}})
	}
	s.post(b.owner, "/routines/approve", url.Values{"up_to": {"999999999"}})
	s.post(b.owner, "/routines/settings", url.Values{"shifts": {"01:00"}, "open": {"02:00"}, "close": {"03:00"}})
	s.post(b.owner, "/routines/discard", nil)
	if s.fingerprint(s.owner.Workspace.ID) != was {
		t.Error("B changed A")
	}
}

// Every repository method that takes a business stops at its edge, even
// when a caller above forgot to check.
func TestRoutineRepositoryKeepsBusinessesApart(t *testing.T) {
	s := newStation(t, "e2e_routines_repo")
	b := s.second(t)
	before := s.fingerprint(b.ws)
	s.open()
	a, repo := s.owner.Workspace.ID, repository.NewRoutineRepository(repository.New(s.pool))
	missing := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, repository.ErrNotFound) {
			t.Errorf("%s: %v, want not found", name, err)
		}
		if s.fingerprint(b.ws) != before {
			t.Fatalf("%s changed another business", name)
		}
	}
	ok := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if s.fingerprint(b.ws) != before {
			t.Fatalf("%s changed another business", name)
		}
	}
	none := func(name string, list []domain.Round, err error) {
		t.Helper()
		ok(name, err)
		if slices.ContainsFunc(list, func(r domain.Round) bool { return r.WorkspaceID != a }) {
			t.Errorf("%s lists another business's rounds", name)
		}
	}
	_, err := repo.Get(s.ctx, a, b.routine)
	missing("Get", err)
	x, err := repo.Get(s.ctx, b.ws, b.routine)
	if err != nil {
		t.Fatal(err)
	}
	x.WorkspaceID = a
	missing("Update", repo.Update(s.ctx, x, s.now))
	mine, err := repo.List(s.ctx, a)
	ok("List", err)
	if slices.ContainsFunc(mine, func(r domain.Routine) bool { return r.WorkspaceID != a }) {
		t.Error("List shows another business's routines")
	}
	named := mine[0]
	named.StaffID = b.staff
	missing("Update with their person", repo.Update(s.ctx, named, s.now))
	for _, st := range []string{"active", "paused", "removed"} {
		missing("SetStatus "+st, repo.SetStatus(s.ctx, a, b.routine, st, s.now))
	}
	_, err = repo.Round(s.ctx, a, b.open)
	missing("Round", err)
	_, _, _, err = repo.Photo(s.ctx, a, b.done)
	missing("Photo", err)
	missing("Check", repo.Check(s.ctx, a, b.submitted, true, "", "A", s.now))
	missing("Check back", repo.Check(s.ctx, a, b.submitted, false, "no", "A", s.now))
	missing("Done", repo.Done(s.ctx, a, b.open, repository.Finish{Name: "A", At: s.now, PhotoType: "image/png", Photo: []byte("x"), Repair: &domain.Task{Title: "x", Priority: "low"}, SameAs: b.repair}))
	repairs, err := repo.OpenRepairs(s.ctx, a, b.routine)
	ok("OpenRepairs", err)
	if len(repairs) != 0 {
		t.Error("OpenRepairs lists another business's repair")
	}
	seen, err := repo.DraftPrint(s.ctx, a, 1<<30)
	ok("DraftPrint", err)
	_, err = repo.Approve(s.ctx, a, 0, 1<<30, seen, s.now)
	ok("Approve", err)
	ok("DiscardDrafts", repo.DiscardDrafts(s.ctx, a))
	ok("SaveSettings", repo.SaveSettings(s.ctx, a, routines.Settings{ShiftStarts: []int{1}, Kitchen: &routines.Window{From: 1, To: 2}}, s.now))
	ok("SaveCookUntil", repo.SaveCookUntil(s.ctx, a, 60))
	ok("SaveSite", repo.SaveSite(s.ctx, a, routines.Site{Has: []string{"fuel"}}))
	ok("SavePackage", repo.SavePackage(s.ctx, a, "gas-station-24h", routines.Site{}))
	_, err = repo.Stage(s.ctx, a, 0, []routines.Template{{Key: "zebra-main", Title: "Same key", Category: "store", Department: "store", Role: "Cashier", Priority: "low", Cadence: "daily at 05:00", Steps: []string{"x"}}})
	ok("Stage with their key", err)
	set, err := repo.Settings(s.ctx, a)
	ok("Settings", err)
	site, err := repo.Site(s.ctx, a)
	ok("Site", err)
	key, _, err := repo.Package(s.ctx, a)
	ok("Package", err)
	if set.ShiftStarts[0] != 1 || len(site.Jurisdictions) != 0 || key != "gas-station-24h" {
		t.Errorf("A reads another business's settings: %v %v %s", set, site, key)
	}
	ids, _, err := repo.Report(s.ctx, a, 0, 0, "low_stock", "milk", b.token, true, s.now, nil)
	ok("Report with their token", err)
	if len(ids) == 0 || slices.Contains(ids, b.done) {
		t.Errorf("their token led to %v", ids)
	}
	list, err := repo.Open(s.ctx, a)
	none("Open", list, err)
	list, err = repo.Waiting(s.ctx, a)
	none("Waiting", list, err)
	list, err = repo.Between(s.ctx, a, s.now.AddDate(-1, 0, 0), s.now.AddDate(1, 0, 0))
	none("Between", list, err)
	list, err = repo.DueOrDone(s.ctx, a, s.now.AddDate(-1, 0, 0), s.now.AddDate(1, 0, 0))
	none("DueOrDone", list, err)
	list, err = repo.ClaimAlerts(s.ctx, a, s.now.Add(12*time.Hour), time.Hour)
	none("ClaimAlerts", list, err)
	ok("ReleaseAlerts", repo.ReleaseAlerts(s.ctx, a, []int{b.open, b.submitted, b.done}))
	list, err = repo.ClaimReports(s.ctx, a, s.now, time.Time{})
	none("ClaimReports", list, err)
	ok("ReleaseReports", repo.ReleaseReports(s.ctx, a, []int{b.open, b.submitted, b.done}))
	_, err = repo.ClaimSummary(s.ctx, a, s.now)
	ok("ClaimSummary", err)
	on, err := repo.OnShift(s.ctx, a, s.now)
	ok("OnShift", err)
	titles, err := repo.JobTitles(s.ctx, a)
	ok("JobTitles", err)
	hours, err := repo.HoursBetween(s.ctx, a, s.now.Add(-2*time.Hour), s.now)
	ok("HoursBetween", err)
	if _, here := on[b.staff]; here || titles[b.staff] != "" || hours[b.staff] != 0 {
		t.Error("A sees another business's staff")
	}
	events, err := repo.Events(s.ctx, b.ws)
	ok("Events", err)
	if !slices.Equal(events, []string{"low_stock"}) {
		t.Errorf("B's events: %v", events)
	}
}

// Alerts and summaries go to the owners and admins of the business they
// are about, and say nothing about any other.
func TestRoutineEmailsKeepBusinessesApart(t *testing.T) {
	s := newStation(t, "e2e_routines_mail_apart")
	b := s.second(t)
	s.open()
	s.only("cooler-temps", "zebra-main")
	for range 40 { // into the next morning, past both summaries
		s.now = s.now.Add(30 * time.Minute)
		s.tick()
	}
	theirs := map[string]bool{"stranger@example.com": true}
	ours := map[string]bool{"owner@example.com": true, "admin@example.com": true}
	got := map[string]int{}
	for _, m := range s.mail.sent {
		text := m.Subject + m.Body
		about := strings.Contains(text, "ZEBRA")
		if about && !theirs[m.To] || !about && !ours[m.To] {
			t.Errorf("%s got %q", m.To, m.Subject)
		}
		if about && strings.Contains(text, "cooler and freezer") {
			t.Errorf("B's email tells about A: %s", text)
		}
		kind := "alert "
		if strings.Contains(m.Subject, "rounds") {
			kind = "summary "
		}
		got[kind+m.To]++
	}
	for _, want := range []string{"alert owner@example.com", "alert admin@example.com", "alert stranger@example.com",
		"summary owner@example.com", "summary admin@example.com", "summary stranger@example.com"} {
		if got[want] == 0 {
			t.Errorf("no %s: %v", want, got)
		}
	}
	if n := s.count(`SELECT count(*) FROM routine_rounds d JOIN routines r ON r.id = d.routine_id WHERE d.workspace_id <> r.workspace_id`); n != 0 {
		t.Errorf("%d rounds belong to one business and their routine to another", n)
	}
	_ = b
}

// The positive control: B's own owner reaches everything A is refused, so
// the refusals above are not a broken fixture.
func TestSecondBusinessWorksForItself(t *testing.T) {
	s := newStation(t, "e2e_routines_control")
	b := s.second(t)
	for _, path := range []string{fmt.Sprintf("/routines/%d/edit", b.routine), fmt.Sprintf("/rounds/%d", b.open), fmt.Sprintf("/rounds/%d/photo", b.done), "/routines", "/routines/report?range=day"} {
		if !strings.Contains(s.get(b.owner, path), "ZEBRA") {
			t.Errorf("%s shows B nothing", path)
		}
	}
	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	if rec := s.upload(b.owner, fmt.Sprintf("/rounds/%d/done", b.open), "photo", pic.Bytes(), map[string]string{"broken": "door", "same_as": fmt.Sprint(b.repair)}); rec.Code != http.StatusSeeOther {
		t.Errorf("finish: %d", rec.Code)
	}
	if s.count(`SELECT count(*) FROM task_comments WHERE task_id = $1`, b.repair) != 1 {
		t.Error("B's own repair was not reused")
	}
	if s.post(b.owner, fmt.Sprintf("/rounds/%d/check", b.submitted), url.Values{"ok": {"1"}}); s.status(b.submitted) != "done" {
		t.Error("B could not check its own round")
	}
}
