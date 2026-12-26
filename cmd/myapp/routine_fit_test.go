package main

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/routines"
	"aumkeeper/internal/services"
)

// A published week whose crew can't do the routines gets one notice, with
// better times for recommended work that an owner or admin applies with one
// tap and can undo. What a rule or safety asks for is never moved, one
// person alone at night is never sent away from the counter, and publishing
// is never stopped (#1429).
func TestCrewFitsTheRoutines(t *testing.T) {
	s := newStation(t, "e2e_routine_fit")
	s.open()
	// Floor care is recommended work away from the counter at 02:00; the
	// alcohol lock-up at 01:45 is a rule.
	s.only("floor-care", "alcohol-hours")
	repos := repository.New(s.pool)
	svc := services.NewRoutineService(repository.NewRoutineRepository(repos), services.NewTaskService(repository.NewTaskRepository(repos)), nil).
		WithClock(func() time.Time { return s.now })
	r := render.NewRenderer(loadTemplates(t), false)
	fit := handlers.NewRoutineFitHandler(r, svc, nil)
	for _, p := range []string{"GET /routines/fit", "POST /routines/fit/apply", "POST /routines/fit/undo/{batch}"} {
		s.mux.Handle(p, fit)
	}
	schedule := handlers.NewScheduleHandler(r, services.NewScheduleService(repository.NewShiftRepository(repos), repository.NewPayrollRepository(repos)),
		services.NewStaffService(repository.NewStaffRepository(repos)), nil).WithRoutines(svc)
	s.mux.Handle("GET /schedule", schedule)
	s.mux.Handle("POST /schedule/publish", schedule)

	const week = "2026-12-28"
	page := "/routines/fit?week=" + week
	cadence := func(key string) (c string) {
		t.Helper()
		if err := s.pool.QueryRow(s.ctx, `SELECT cadence FROM routines WHERE key = $1 AND workspace_id = $2`, key, s.owner.Workspace.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	floor, rule := cadence("floor-care"), cadence("alcohol-hours")
	if got := s.get(s.owner, page); !strings.Contains(got, "Nothing to check for this week") {
		t.Fatalf("nothing published, yet: %s", got)
	}

	// One cashier by day, two people in the afternoon, one at night, and
	// nobody on Wednesday night. The week is planned as drafts.
	staff := func(name, job string) (id int) {
		if err := s.pool.QueryRow(s.ctx, `INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status) VALUES ($1, $2, 'Test', $3, $4, 'active') RETURNING id`,
			s.owner.Workspace.ID, name, strings.ToLower(name)+"@example.com", job).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	morning, afternoon := staff("Morning", "Cashier"), staff("Afternoon", "Cashier")
	shift := func(who int, day time.Time, from, hours int) {
		start := day.Add(time.Duration(from) * time.Hour)
		s.exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at) VALUES ($1, $2, $3, $4)`, s.owner.Workspace.ID, who, start, start.Add(time.Duration(hours)*time.Hour))
	}
	loc, _ := time.LoadLocation("America/Chicago")
	for d := range 7 {
		day := time.Date(2026, 12, 28+d, 0, 0, 0, 0, loc)
		shift(morning, day, 6, 8)
		shift(afternoon, day, 14, 8)
		shift(s.cookID, day, 14, 8)
		if d != 2 {
			shift(s.cashierID, day, 22, 8)
		}
	}
	if got := s.get(s.owner, "/schedule?week="+week); strings.Contains(got, "Your routines and this week's crew") {
		t.Error("a week of drafts was checked before it was published")
	}
	// Publishing goes ahead whatever the routines need.
	form := url.Values{"week": {week}}
	for _, m := range regexp.MustCompile(`name="ack" value="([^"]+)"`).FindAllStringSubmatch(s.get(s.owner, "/schedule?week="+week), -1) {
		form.Add("ack", m[1])
	}
	if rec := s.post(s.owner, "/schedule/publish", form); !strings.Contains(rec.Header().Get("Location"), "msg=published") {
		t.Fatalf("publish: %d %s", rec.Code, rec.Header().Get("Location"))
	}

	// One notice for the week, on the schedule, for owners and admins.
	got := s.get(s.admin, "/schedule?week="+week)
	if n := strings.Count(got, "Your routines and this week's crew"); n != 1 || !strings.Contains(got, page) || !strings.Contains(got, "nobody is planned") || !strings.Contains(got, "more people are needed") {
		t.Errorf("schedule notice (%d): %s", n, got)
	}
	if got := s.get(s.cashier, "/schedule?week="+week); strings.Contains(got, "Your routines and this week's crew") {
		t.Error("a member sees the routines notice")
	}
	if got := s.get(s.stranger, "/schedule?week="+week); strings.Contains(got, "Your routines and this week's crew") {
		t.Error("another business sees this one's notice")
	}

	got = s.get(s.owner, page)
	for _, want := range []string{"Nobody is planned for this shift", "Wed, Dec 30, 10:00 PM to 6:00 AM", "for a rule or for safety", "takes the only person away", "Use these times", "send someone alone outside"} {
		if !strings.Contains(got, want) {
			t.Errorf("the week's page lacks %q: %s", want, got)
		}
	}
	picks := regexp.MustCompile(`name="move" value="([^"]+)"`).FindAllStringSubmatch(got, -1)
	if len(picks) != 1 {
		t.Fatalf("suggestions %v", picks)
	}
	p, ok := services.ParseFitPick(picks[0][1])
	if !ok || p.From != floor {
		t.Fatalf("suggested %+v", p)
	}
	c, err := routines.ParseCadence(p.To)
	if err != nil {
		t.Fatal(err)
	}
	// Away from the counter: by day, and done before the night starts.
	if c.At < 14*60 || c.At+180 > 22*60 {
		t.Errorf("floor care suggested at %02d:%02d, when one person is alone or about to be", c.At/60, c.At%60)
	}

	// Nobody can use the form to move a rule, to send the clerk away at
	// night, or to change another business; a member can't use it at all.
	var ruleID int
	if err := s.pool.QueryRow(s.ctx, `SELECT id FROM routines WHERE key = 'alcohol-hours' AND workspace_id = $1`, s.owner.Workspace.ID).Scan(&ruleID); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		services.FitPick{ID: ruleID, From: rule, To: "every 1 days at 15:00"}.String(),
		services.FitPick{ID: p.ID, From: floor, To: "every 1 days at 23:00"}.String(),
		services.FitPick{ID: p.ID, From: floor, To: "every 2 days at 15:00"}.String(),
	}
	for _, v := range bad {
		if rec := s.post(s.owner, "/routines/fit/apply", url.Values{"week": {week}, "move": {v}}); !strings.Contains(rec.Header().Get("Location"), "err=nomoves") {
			t.Errorf("%s: %d %s", v, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := s.post(s.cashier, "/routines/fit/apply", url.Values{"week": {week}, "move": {picks[0][1]}}); rec.Code != http.StatusForbidden {
		t.Errorf("a member applied times: %d", rec.Code)
	}
	if rec := s.post(s.stranger, "/routines/fit/apply", url.Values{"week": {week}, "move": {picks[0][1]}}); !strings.Contains(rec.Header().Get("Location"), "err=nomoves") {
		t.Errorf("another business: %s", rec.Header().Get("Location"))
	}
	if cadence("floor-care") != floor || cadence("alcohol-hours") != rule {
		t.Fatal("a refused tap changed a routine")
	}

	// One tap applies it, and says what changed.
	rec := s.post(s.admin, "/routines/fit/apply", url.Values{"week": {week}, "move": {picks[0][1]}})
	m := regexp.MustCompile(`applied=(\d+)`).FindStringSubmatch(rec.Header().Get("Location"))
	if m == nil {
		t.Fatalf("apply: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if cadence("floor-care") != p.To || cadence("alcohol-hours") != rule {
		t.Errorf("after the tap: %s, %s", cadence("floor-care"), cadence("alcohol-hours"))
	}
	if n := s.count(`SELECT count(*) FROM routines WHERE workspace_id = $1 AND status = 'active'`, s.owner.Workspace.ID); n != 2 {
		t.Errorf("%d routines on after the tap, want the same 2", n)
	}
	got = s.get(s.admin, page+"&applied="+m[1])
	if !strings.Contains(got, "New times saved for 1 routine") || !strings.Contains(got, "/routines/fit/undo/"+m[1]) || strings.Contains(got, "takes the only person away") {
		t.Errorf("after the tap: %s", got)
	}
	// The rule still needs someone on Wednesday night.
	if !strings.Contains(got, "for a rule or for safety") {
		t.Error("the empty night is no longer mentioned")
	}

	// Another business can't undo it; the owner can, once.
	if rec := s.post(s.stranger, "/routines/fit/undo/"+m[1], url.Values{"week": {week}}); !strings.Contains(rec.Header().Get("Location"), "err=missing") {
		t.Errorf("another business undid it: %s", rec.Header().Get("Location"))
	}
	if cadence("floor-care") != p.To {
		t.Fatal("another business's undo changed a routine")
	}
	rec = s.post(s.owner, "/routines/fit/undo/"+m[1], url.Values{"week": {week}})
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "undone=1-0") || cadence("floor-care") != floor {
		t.Errorf("undo: %s, now %s", loc, cadence("floor-care"))
	}
	if rec := s.post(s.owner, "/routines/fit/undo/"+m[1], url.Values{"week": {week}}); !strings.Contains(rec.Header().Get("Location"), "err=undone") {
		t.Errorf("undone twice: %s", rec.Header().Get("Location"))
	}

	// A routine changed again after the tap keeps the owner's change.
	rec = s.post(s.owner, "/routines/fit/apply", url.Values{"week": {week}, "move": {picks[0][1]}})
	m = regexp.MustCompile(`applied=(\d+)`).FindStringSubmatch(rec.Header().Get("Location"))
	if m == nil {
		t.Fatalf("apply again: %s", rec.Header().Get("Location"))
	}
	s.exec(`UPDATE routines SET cadence = 'every 1 days at 15:30' WHERE key = 'floor-care' AND workspace_id = $1`, s.owner.Workspace.ID)
	rec = s.post(s.owner, "/routines/fit/undo/"+m[1], url.Values{"week": {week}})
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "undone=0-1") || cadence("floor-care") != "every 1 days at 15:30" {
		t.Errorf("undo after a change: %s, now %s", loc, cadence("floor-care"))
	}
	if got := s.get(s.owner, page+"&undone=0-1"); !strings.Contains(got, "kept the new time") {
		t.Errorf("undo notice: %s", got)
	}
}
