package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/rounds"
	"aumkeeper/internal/routines"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

type outbox struct {
	mu    sync.Mutex
	sent  []mail.Message
	fail  bool
	tries int
}

func (o *outbox) Send(_ context.Context, m mail.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tries++
	if o.fail {
		return fmt.Errorf("down")
	}
	o.sent = append(o.sent, m)
	return nil
}

// station is a 24-hour store in Chicago with a clock the test moves.
type station struct {
	t                                     *testing.T
	ctx                                   context.Context
	pool                                  *pgxpool.Pool
	now                                   time.Time
	mux                                   *http.ServeMux
	mail                                  *outbox
	worker                                *rounds.Worker
	owner, admin, cook, cashier, stranger domain.Account
	cookID, cashierID                     int
}

func newStation(t *testing.T, schema string) *station {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s := &station{t: t, ctx: ctx, pool: isolatedPool(t, ctx, dbURL, schema), mail: &outbox{}, mux: http.NewServeMux()}
	if err := db.Migrate(ctx, s.pool); err != nil {
		t.Fatal(err)
	}
	s.at("2026-12-23 13:05")
	clock := func() time.Time { return s.now }
	repos := repository.New(s.pool)
	staff := services.NewStaffService(repository.NewStaffRepository(repos))
	tasks := services.NewTaskService(repository.NewTaskRepository(repos))
	entries := services.NewTimeClockService(repository.NewStaffRepository(repos), repository.NewTimeEntryRepository(repos))
	repo := repository.NewRoutineRepository(repos)
	svc := services.NewRoutineService(repo, tasks, nil).WithClock(clock)
	r := render.NewRenderer(loadTemplates(t), false)
	h := handlers.NewRoutinesHandler(r, svc, staff, nil)
	h.WithResults(services.NewResultsService(repo, services.NewReportService(repository.NewReportRepository(repos), time.UTC), nil).WithClock(clock))
	registerRoutines(s.mux, h)
	s.mux.Handle("/myday", handlers.NewMyDayHandler(r, services.NewMyDayService(repository.NewMyDayRepository(repos), tasks, entries, nil), tasks, nil).WithRoutines(svc))
	s.worker = &rounds.Worker{Repo: repo, People: repository.NewDigestStore(repos), Mail: s.mail, BaseURL: "https://app.test", Loc: time.UTC, Now: clock}

	s.owner = newAccount(t, ctx, s.pool, "owner@example.com")
	s.owner.Role = domain.RoleOwner
	s.stranger = newAccount(t, ctx, s.pool, "stranger@example.com")
	s.stranger.Role = domain.RoleOwner
	// Both shops keep Chicago time, in the database and signed in.
	s.exec(`UPDATE workspaces SET time_zone = 'America/Chicago'`)
	s.owner.Workspace.TimeZone, s.stranger.Workspace.TimeZone = "America/Chicago", "America/Chicago"
	accounts := repository.NewAccountRepository(repos)
	join := func(email, role, job string) (domain.Account, int) {
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		s.exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, s.owner.Workspace.ID, u.ID, role)
		id := 0
		if job != "" {
			if err := s.pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status, user_id) VALUES ($1, $2, 'Test', $3, $4, 'active', $5) RETURNING id`,
				s.owner.Workspace.ID, job, email, job, u.ID).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
		return domain.Account{User: u, Workspace: s.owner.Workspace, Role: role}, id
	}
	s.admin, _ = join("admin@example.com", domain.RoleAdmin, "")
	s.cook, s.cookID = join("cook@example.com", domain.RoleMember, "Kitchen staff")
	s.cashier, s.cashierID = join("cashier@example.com", domain.RoleMember, "Night cashier")
	return s
}

func (s *station) at(local string) {
	s.t.Helper()
	loc, _ := time.LoadLocation("America/Chicago")
	v, err := time.ParseInLocation("2006-01-02 15:04", local, loc)
	if err != nil {
		s.t.Fatal(err)
	}
	s.now = v
}

func (s *station) exec(q string, a ...any) {
	s.t.Helper()
	if _, err := s.pool.Exec(s.ctx, q, a...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *station) count(q string, a ...any) int {
	s.t.Helper()
	var n int
	if err := s.pool.QueryRow(s.ctx, q, a...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *station) tick() int {
	s.t.Helper()
	n, err := s.worker.RunOnce(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *station) serve(acct domain.Account, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	asAccount(acct, s.mux).ServeHTTP(rec, req)
	return rec
}

func (s *station) get(acct domain.Account, path string) string {
	return html.UnescapeString(s.serve(acct, httptest.NewRequest(http.MethodGet, path, nil)).Body.String())
}

func (s *station) post(acct domain.Account, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return s.serve(acct, req)
}

func (s *station) upload(acct domain.Account, path, field string, file []byte, form map[string]string) *httptest.ResponseRecorder {
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range form {
		_ = m.WriteField(k, v)
	}
	if file != nil {
		f, _ := m.CreateFormFile(field, "file")
		_, _ = f.Write(file)
	}
	_ = m.Close()
	req := httptest.NewRequest(http.MethodPost, path, &b)
	req.Header.Set("Content-Type", m.FormDataContentType())
	return s.serve(acct, req)
}

// importRoutines uploads a spreadsheet and, when the preview shows a
// button to add it, presses it. It returns the last answer.
func (s *station) importRoutines(acct domain.Account, file []byte) *httptest.ResponseRecorder {
	rec := s.upload(acct, "/routines/import", "file", file, nil)
	page := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(page, `name="save"`) {
		return rec
	}
	form := map[string]string{"save": "1"}
	for _, name := range []string{"data", "sheet"} {
		if m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page); m != nil {
			form[name] = html.UnescapeString(m[1])
		}
	}
	return s.upload(acct, "/routines/import", "", nil, form) // as the preview's form sends it: multipart
}

// reviewed is the approval form as the owner's page shows it now.
func (s *station) reviewed() url.Values {
	page, form := s.get(s.owner, "/routines"), url.Values{}
	for _, name := range []string{"up_to", "seen"} {
		if m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page); m != nil {
			form.Set(name, m[1])
		}
	}
	return form
}

// site says the store is in Bossier City and has everything.
func (s *station) site() {
	s.t.Helper()
	form := url.Values{"place": {"us-la-bossier-city"}, "night": {"night_two"}}
	for f := range routines.Features {
		form.Add("has", f)
	}
	if rec := s.post(s.owner, "/routines/site", form); rec.Code != http.StatusSeeOther {
		s.t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
}

// open activates the full package with three shifts and a kitchen.
func (s *station) open() {
	s.t.Helper()
	s.post(s.owner, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {"10:00"}, "close": {"01:00"}})
	s.site()
	s.post(s.owner, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
	if rec := s.post(s.owner, "/routines/approve", s.reviewed()); rec.Header().Get("Location") != "/routines?msg=approved" {
		s.t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
}

func (s *station) round(key string) int {
	s.t.Helper()
	return s.count(`SELECT d.id FROM routine_rounds d JOIN routines r ON r.id = d.routine_id WHERE r.key = $1 ORDER BY d.occurs_at DESC LIMIT 1`, key)
}

func (s *station) status(id int) (st string) {
	s.t.Helper()
	if err := s.pool.QueryRow(s.ctx, `SELECT status FROM routine_rounds WHERE id = $1`, id).Scan(&st); err != nil {
		s.t.Fatal(err)
	}
	return st
}

// only keeps one routine running, so a test can reason about it.
func (s *station) only(keys ...string) {
	s.exec(`UPDATE routines SET status = 'paused' WHERE NOT key = ANY($1) AND status <> 'removed'`, keys)
}

func TestRoutinesWithoutDB(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewRoutinesHandler(render.NewRenderer(loadTemplates(t), false), nil, nil, nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/routines", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "can't be loaded right now") {
		t.Fatalf("%d", rec.Code)
	}
}

// Nothing runs until the owner, and only the owner, says so, and only when
// the facts it depends on are known.
func TestRoutinesNeedTheOwner(t *testing.T) {
	s := newStation(t, "e2e_routines_owner")
	if rec := s.post(s.admin, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("prepared a set for an unknown store: %d", rec.Code)
	}
	s.site()
	if rec := s.post(s.admin, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("stage: %d %s", rec.Code, rec.Body)
	}
	drafts := s.count(`SELECT count(*) FROM routines WHERE status = 'draft'`)
	s.post(s.admin, "/routines/stage", url.Values{"package": {"gas-station-24h"}}) // shares every module
	if n := s.count(`SELECT count(*) FROM routines`); n != drafts || n < 80 {
		t.Fatalf("staged twice: %d then %d", drafts, n)
	}
	s.at("2026-12-26 13:05")
	if s.tick() != 0 || s.count(`SELECT count(*) FROM routine_rounds`)+s.count(`SELECT count(*) FROM tasks`) != 0 {
		t.Fatal("a draft made work")
	}
	page := s.get(s.owner, "/routines")
	for _, want := range []string{"Waiting for the owner", "The times your shifts start are needed", "Your kitchen hours are needed", "Shift lead", "Check first:"} {
		if !strings.Contains(page, want) {
			t.Errorf("review page lacks %q", want)
		}
	}
	if rec := s.post(s.owner, "/routines/approve", s.reviewed()); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("approved without shift times: %d", rec.Code)
	}
	s.post(s.owner, "/routines/settings", url.Values{"shifts": {"06:00,14:00,22:00"}, "open": {"10:00"}, "close": {"22:00"}})
	if rec := s.post(s.admin, "/routines/approve", s.reviewed()); rec.Code != http.StatusUnprocessableEntity || s.count(`SELECT count(*) FROM routines WHERE status = 'active'`) != 0 {
		t.Fatalf("an admin turned them on: %d", rec.Code)
	}
	// A draft cannot be switched on one by one either.
	id := s.count(`SELECT min(id) FROM routines`)
	s.post(s.admin, fmt.Sprintf("/routines/%d/status", id), url.Values{"status": {"active"}})
	if s.count(`SELECT count(*) FROM routines WHERE status = 'active'`) != 0 {
		t.Fatal("a draft went live without approval")
	}
	for _, acct := range []domain.Account{s.cook, s.stranger} {
		s.post(acct, "/routines/approve", s.reviewed())
		s.post(acct, fmt.Sprintf("/routines/%d/status", id), url.Values{"status": {"removed"}, "sure": {"1"}})
	}
	if s.count(`SELECT count(*) FROM routines WHERE status = 'draft'`) != drafts {
		t.Fatal("someone else changed the drafts")
	}
	if rec := s.post(s.owner, "/routines/approve", s.reviewed()); rec.Code != http.StatusSeeOther {
		t.Fatalf("approve: %d", rec.Code)
	}
	if off := s.count(`SELECT count(*) FROM routines WHERE status = 'paused'`); off != 8 {
		t.Errorf("%d start paused, want 8", off)
	}
	if n := s.count(`SELECT count(*) FROM routines WHERE staff_id IS NOT NULL`); n != 0 {
		t.Errorf("%d routines were given to a person nobody chose", n)
	}
	if n := s.count(`SELECT count(*) FROM routine_rounds`); n != 0 {
		t.Errorf("%d rounds before anything was due", n)
	}
}

// A day of the worker's minutes makes each round once, with several
// machines racing, and marks the ones nobody did as missed.
func TestRoundsAreMadeOnce(t *testing.T) {
	s := newStation(t, "e2e_routines_once")
	s.at("2026-12-23 00:00")
	s.open()
	s.only("store-round", "store-round-night", "chicken-cook", "cooler-temps", "door-lock-check")
	machines := []rounds.Worker{*s.worker, *s.worker, *s.worker} // each has its own
	end := s.now.Add(25 * time.Hour)
	for s.now = s.now.Add(time.Minute); s.now.Before(end); s.now = s.now.Add(10 * time.Minute) {
		var wg sync.WaitGroup
		for i := range machines {
			wg.Add(1)
			go func() { defer wg.Done(); _, _ = machines[i].RunOnce(s.ctx) }()
		}
		wg.Wait()
	}
	for key, want := range map[string]int{
		"store-round": 16, "store-round-night": 4, "chicken-cook": 15 /* 10:00 to 01:00 */, "cooler-temps": 6, "door-lock-check": 3, /* 04:00, 20:00, 00:00 */
	} {
		got := s.count(`SELECT count(*) FROM routine_rounds d JOIN routines r ON r.id = d.routine_id WHERE r.key = $1`, key)
		if got != want {
			t.Errorf("%s: %d rounds, want %d", key, got, want)
		}
	}
	if n := s.count(`SELECT count(*) FROM (SELECT routine_id FROM routine_rounds WHERE status = 'open' GROUP BY 1 HAVING count(*) > 1) x`); n != 0 {
		t.Errorf("%d routines have more than one open round", n)
	}
	if s.count(`SELECT count(*) FROM routine_rounds WHERE status = 'done'`) != 0 {
		t.Error("the system marked work done")
	}
	// Down for two days: nothing is made up for the time nobody could see.
	before := s.count(`SELECT count(*) FROM routine_rounds`)
	s.now = s.now.Add(48 * time.Hour)
	if n := s.tick(); n > 4 || s.count(`SELECT count(*) FROM routine_rounds`) != before+n {
		t.Errorf("%d rounds after downtime", n)
	}
	if s.tick() != 0 {
		t.Error("the same minute made rounds twice")
	}
}

// Who sees a round, what it takes to finish it, and what a bad reading does.
func TestRoundProofAndRoles(t *testing.T) {
	s := newStation(t, "e2e_routines_proof")
	s.open()
	s.only("chicken-cook", "store-round", "restroom-deep", "drawer-start")
	s.at("2026-12-23 14:01")
	s.tick()
	chicken := s.round("chicken-cook")
	path := fmt.Sprintf("/rounds/%d", chicken)

	// Off shift: nothing. On a published overnight shift or clocked in: their work.
	if strings.Contains(s.get(s.cook, "/myday"), "Hourly chicken check") {
		t.Error("someone off shift was given work")
	}
	s.exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at) VALUES ($1, $2, $3, $4, now())`, s.owner.Workspace.ID, s.cookID, s.now.Add(-time.Hour), s.now.Add(12*time.Hour))
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-2*time.Hour))
	if p := s.get(s.cook, "/myday"); !strings.Contains(p, "Hourly chicken check") || !strings.Contains(p, "Store and restroom round") || strings.Contains(p, "Count the drawer in") {
		t.Error("the cook should see kitchen work and shared work, not the till")
	}
	// Planned is not present: until the cook clocks in, it is everyone's.
	if !strings.Contains(s.get(s.cashier, "/myday"), "Hourly chicken check") {
		t.Error("a planned cook who is not here yet hides the kitchen work")
	}
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cookID, s.now)
	if p := s.get(s.cashier, "/myday"); strings.Contains(p, "Hourly chicken check") || !strings.Contains(p, "Count the drawer in") {
		t.Error("the cashier should see the till, not the kitchen")
	}
	if rec := s.post(s.cashier, path+"/done", url.Values{"proof0": {"170"}}); rec.Header().Get("Location") != "/myday?err=round_not_yours" {
		t.Errorf("cashier recorded kitchen work: %s", rec.Header().Get("Location"))
	}
	for _, p := range []string{path, path + "/photo"} {
		if body := s.get(s.stranger, p); strings.Contains(body, "Chicken") {
			t.Errorf("another business can open %s", p)
		}
	}
	s.post(s.stranger, path+"/done", url.Values{"proof0": {"170"}})

	// No reading, no "done".
	for _, v := range []string{"", "hot", "NaN"} {
		if rec := s.post(s.cook, path+"/done", url.Values{"proof0": {v}, "note": {"keep me"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "keep me") {
			t.Errorf("reading %q: %d", v, rec.Code)
		}
	}
	if s.status(chicken) != "open" {
		t.Fatal("finished without a reading")
	}
	// A low reading is kept as it is and flagged.
	if rec := s.post(s.cook, path+"/done", url.Values{"proof0": {"158.5"}}); rec.Header().Get("Location") != "/myday?msg=round_flagged" {
		t.Fatalf("low reading: %s", rec.Header().Get("Location"))
	}
	if n := s.count(`SELECT count(*) FROM routine_rounds WHERE id = $1 AND status = 'done' AND out_of_range AND done_by_staff = $2 AND readings->0->>'value' = '158.5'`, chicken, s.cookID); n != 1 {
		t.Error("the low reading was not kept")
	}
	if rec := s.post(s.cook, path+"/done", url.Values{"proof0": {"170"}}); rec.Header().Get("Location") != "/myday?err=round_closed" {
		t.Error("a finished round was overwritten")
	}
	if p := s.get(s.owner, "/routines/report"); !strings.Contains(p, "158.5°F, outside its limit") {
		t.Error("the handover hides the low reading")
	}

	// Each problem gets its own repair, unless the person says it is one
	// that is already open.
	broken := func(acct domain.Account, what string, same int) {
		s.post(acct, fmt.Sprintf("/rounds/%d/done", s.round("store-round")), url.Values{"broken": {what}, "same_as": {fmt.Sprint(same)}})
	}
	broken(s.cook, "Restroom lock is broken", 0)
	lock := s.count(`SELECT id FROM tasks WHERE title = 'Repair: Restroom lock is broken' AND staff_id IS NULL`)
	s.at("2026-12-23 15:01")
	s.tick()
	if p := s.get(s.cashier, fmt.Sprintf("/rounds/%d", s.round("store-round"))); !strings.Contains(p, "Repair: Restroom lock is broken") {
		t.Error("the open repair is not offered")
	}
	broken(s.cashier, "Lock still broken", lock)
	s.at("2026-12-23 16:01")
	s.tick()
	broken(s.cashier, "Ice machine leaks", 0)
	if tasks, notes := s.count(`SELECT count(*) FROM tasks`), s.count(`SELECT count(*) FROM task_comments WHERE task_id = $1`, lock); tasks != 2 || notes != 1 {
		t.Errorf("%d repairs, %d comments, want 2 and 1", tasks, notes)
	}

	// A photo is required, must be a photo, and a manager checks it.
	s.at("2026-12-24 03:00")
	s.tick()
	deep := s.round("restroom-deep")
	dp := fmt.Sprintf("/rounds/%d", deep)
	var img bytes.Buffer
	_ = jpeg.Encode(&img, image.NewRGBA(image.Rect(0, 0, 40, 40)), nil)
	s.exec(`UPDATE routine_rounds SET approval = TRUE WHERE id = $1`, deep)
	if rec := s.upload(s.cashier, dp+"/done", "photo", nil, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("no photo: %d", rec.Code)
	}
	if rec := s.upload(s.cashier, dp+"/done", "photo", []byte("<html>not a photo"), nil); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("fake photo: %d", rec.Code)
	}
	if rec := s.upload(s.cashier, dp+"/done", "photo", img.Bytes(), nil); rec.Header().Get("Location") != "/myday?msg=round_check" {
		t.Fatalf("photo: %d %s", rec.Code, rec.Body)
	}
	if rec := s.serve(s.owner, httptest.NewRequest(http.MethodGet, dp+"/photo", nil)); rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("photo type %q", rec.Header().Get("Content-Type"))
	}
	if rec := s.post(s.cashier, dp+"/check", url.Values{"ok": {"1"}}); rec.Code != http.StatusForbidden || s.status(deep) != "submitted" {
		t.Error("someone approved their own work")
	}
	s.post(s.owner, dp+"/check", url.Values{"ok": {"0"}, "note": {"Floor is still wet"}})
	if s.status(deep) != "open" || !strings.Contains(s.get(s.cashier, dp), "Floor is still wet") {
		t.Error("sending back did not reach the worker")
	}
	s.upload(s.cashier, dp+"/done", "photo", nil, nil) // the first photo still counts
	s.post(s.owner, dp+"/check", url.Values{"ok": {"1"}})
	if s.status(deep) != "done" {
		t.Errorf("approved round is %s", s.status(deep))
	}
}

// Critical rounds nobody did reach the managers, at most once an hour,
// and never blame a person.
func TestLateCriticalRoundsAlertManagers(t *testing.T) {
	s := newStation(t, "e2e_routines_alert")
	s.open()
	s.only("chicken-cook", "store-round")
	s.at("2026-12-23 14:01")
	s.tick()
	if len(s.mail.sent) != 0 {
		t.Fatal("alerted before anything was late")
	}
	s.mail.fail = true
	s.at("2026-12-23 15:01")
	s.tick()
	s.mail.fail = false
	s.now = s.now.Add(rounds.AlertRetry)
	s.tick() // the failed one is tried again
	if len(s.mail.sent) != 2 || !strings.Contains(s.mail.sent[0].Body, "Hourly chicken check: cooked and in date: not done, was due Dec 23, 3:00 PM") || strings.Contains(s.mail.sent[0].Body, "Store and restroom") {
		t.Fatalf("alerts: %+v", s.mail.sent)
	}
	s.at("2026-12-23 15:30")
	s.tick()
	if len(s.mail.sent) != 2 {
		t.Error("alerted twice in an hour")
	}
	for _, m := range s.mail.sent {
		if m.To != "owner@example.com" && m.To != "admin@example.com" {
			t.Errorf("alert went to %s", m.To)
		}
	}
	rep := s.get(s.owner, "/routines/report?range=day")
	if !strings.Contains(rep, "Missed, was due") || strings.Contains(rep, "Who did the work") {
		t.Error("the summary should show the miss and name nobody")
	}
	// Recorded a minute late: accepted, and it shows as late.
	late := s.count(`SELECT id FROM routine_rounds WHERE status = 'missed' AND priority = 'critical' LIMIT 1`)
	s.post(s.owner, fmt.Sprintf("/rounds/%d/done", late), url.Values{"proof0": {"171"}})
	if s.count(`SELECT count(*) FROM routine_rounds WHERE id = $1 AND status = 'done' AND done_at > due_at`, late) != 1 {
		t.Error("work sent just after its hour was lost")
	}
}

func TestReportingAnEvent(t *testing.T) {
	s := newStation(t, "e2e_routines_event")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))
	page := s.get(s.cashier, "/myday")
	token := regexp.MustCompile(`name="token" value="([0-9a-f]{32})"`).FindStringSubmatch(page)
	if token == nil || !strings.Contains(page, "Broken equipment") {
		t.Fatal("no way to report on My Day")
	}
	form := url.Values{"event": {"equipment_failure"}, "what": {"Walk-in cooler is warm"}, "token": {token[1]}}
	for _, want := range []string{"/rounds/1", "/rounds/1"} { // a double tap leads to the same steps
		if rec := s.post(s.cashier, "/rounds/report", form); !strings.HasPrefix(rec.Header().Get("Location"), want) {
			t.Fatalf("report: %s, want %s", rec.Header().Get("Location"), want)
		}
	}
	if r, k := s.count(`SELECT count(*) FROM routine_rounds`), s.count(`SELECT count(*) FROM tasks WHERE priority = 'critical' AND notes LIKE 'Walk-in cooler is warm%'`); r != 1 || k != 1 {
		t.Errorf("%d rounds and %d repairs, want 1 and 1", r, k)
	}
	if p := s.get(s.cashier, fmt.Sprintf("/rounds/%d", s.round("equipment-failure"))); !strings.Contains(p, "Walk-in cooler is warm") {
		t.Error("the round does not say what was reported")
	}
	if rec := s.post(s.stranger, "/rounds/report", form); rec.Header().Get("Location") != "/myday?err=report_none" {
		t.Errorf("another business: %s", rec.Header().Get("Location"))
	}
}

func TestEditPauseAndImport(t *testing.T) {
	s := newStation(t, "e2e_routines_edit")
	s.open()
	s.only("store-round")
	id := s.count(`SELECT id FROM routines WHERE key = 'store-round'`)
	edit := fmt.Sprintf("/routines/%d/edit", id)
	form := url.Values{"title": {"Store round"}, "how_often": {"every 30 minutes"}, "due_minutes": {"30"}, "role": {"Cashier"}, "priority": {"high"}, "steps": {"Look\nFix"}, "staff": {fmt.Sprint(s.cashierID)}}
	if rec := s.post(s.admin, edit, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	other := s.count(`INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status) VALUES ($1, 'X', 'Y', 'x@example.com', '', 'active') RETURNING id`, s.stranger.Workspace.ID)
	form.Set("staff", fmt.Sprint(other))
	if rec := s.post(s.admin, edit, form); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("gave work to another business's staff: %d", rec.Code)
	}
	form.Set("staff", "")
	form.Set("how_often", "every 5 minutes")
	if rec := s.post(s.admin, edit, form); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "15 minutes to 24 hours") {
		t.Errorf("bad timing: %d", rec.Code)
	}
	s.at("2026-12-23 13:31")
	if s.tick() != 1 || s.count(`SELECT count(*) FROM routine_rounds WHERE staff_id = $1 AND title = 'Store round'`, s.cashierID) != 1 {
		t.Error("the edit did not take effect at the next time")
	}
	status := fmt.Sprintf("/routines/%d/status", id)
	s.post(s.admin, status, url.Values{"status": {"paused"}})
	s.at("2026-12-23 20:01")
	if s.tick() != 0 || s.count(`SELECT count(*) FROM routine_rounds WHERE status = 'open'`) != 0 {
		t.Error("a paused routine still has work")
	}
	s.post(s.admin, status, url.Values{"status": {"active"}})
	if s.tick() != 0 {
		t.Error("resuming made a round for time that had passed")
	}

	csv := "Title,Category,How often,Steps,Proof,Priority\n" +
		"Propane cage,Forecourt and fuel,Daily AT 08:00,Count tanks | Lock the cage,number:Full tanks:0:-,high\n" +
		"Bad row,store,whenever,Do it,,high\nAir pump,forecourt,On Equipment failure,Check it,,low\n"
	if rec := s.upload(s.admin, "/routines/import", "file", []byte(csv), nil); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Row 3") || s.count(`SELECT count(*) FROM routines WHERE status = 'draft'`) != 0 {
		t.Fatalf("a bad row should stop the import and be named: %d", rec.Code)
	}
	csv = strings.Replace(csv, "Bad row,store,whenever,Do it,,high\n", "", 1)
	if rec := s.importRoutines(s.admin, []byte(csv)); rec.Code != http.StatusSeeOther {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	// The same file again has nothing to add.
	if rec := s.importRoutines(s.admin, []byte(csv)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "There is nothing new to add") {
		t.Fatalf("import again: %d %s", rec.Code, rec.Body)
	}
	if n := s.count(`SELECT count(*) FROM routines WHERE status = 'draft' AND cadence IN ('every 1 days at 08:00', 'on equipment_failure')`); n != 2 {
		t.Errorf("%d imported drafts, want 2", n)
	}
}

// Defects found in review of the first version, each kept from coming back.
func TestRoutineReviewFindings(t *testing.T) {
	s := newStation(t, "e2e_routines_review")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))
	report := func(what string, n int) {
		s.post(s.cashier, "/rounds/report", url.Values{"event": {"equipment_failure"}, "what": {what}, "token": {fmt.Sprintf("%032d", n)}})
	}
	report("Pump 4 screen is blank", 1)
	s.at("2026-12-23 13:06")
	report("Walk-in cooler is warm", 2)
	if n := s.count(`SELECT count(*) FROM tasks WHERE title IN ('Repair: Pump 4 screen is blank', 'Repair: Walk-in cooler is warm')`); n != 2 {
		t.Errorf("two breakdowns made %d repairs", n)
	}

	// Pausing keeps what a person reported.
	pause := func(key, status string) {
		s.post(s.owner, fmt.Sprintf("/routines/%d/status", s.count(`SELECT id FROM routines WHERE key = $1`, key)), url.Values{"status": {status}, "sure": {"1"}})
	}
	pause("equipment-failure", "paused")
	if n := s.count(`SELECT count(*) FROM routine_rounds WHERE report <> '' AND status = 'open'`); n != 2 {
		t.Errorf("pausing left %d of 2 reports", n)
	}

	// Work sent back stays open when the next round comes, and nobody is
	// told it was not done.
	s.only("chicken-cook")
	s.exec(`UPDATE routines SET approval = TRUE WHERE key = 'chicken-cook'`)
	s.at("2026-12-23 14:01")
	s.tick()
	first := s.round("chicken-cook")
	done := func(acct domain.Account, id int, temp string) string {
		return s.post(acct, fmt.Sprintf("/rounds/%d/done", id), url.Values{"proof0": {temp}}).Header().Get("Location")
	}
	done(s.admin, first, "170")
	if s.post(s.admin, fmt.Sprintf("/rounds/%d/check", first), url.Values{"ok": {"1"}}); s.status(first) != "submitted" {
		t.Error("an admin approved their own round")
	}
	s.at("2026-12-23 17:01")
	s.post(s.owner, fmt.Sprintf("/rounds/%d/check", first), url.Values{"ok": {"0"}, "note": {"Probe the thigh"}})
	s.tick()
	if s.status(first) != "open" {
		t.Errorf("sent-back round is %s", s.status(first))
	}
	for _, m := range s.mail.sent { // the two open breakdowns are rightly there
		if strings.Contains(m.Body, "Chicken") {
			t.Errorf("sent-back work reported as not done: %s", m.Body)
		}
	}
	if loc := done(s.admin, first, "171"); loc != "/myday?msg=round_check" {
		t.Errorf("redoing sent-back work: %s", loc)
	}

	// A bad reading on a round already reported late is emailed too.
	s.exec(`UPDATE routines SET approval = FALSE WHERE key = 'chicken-cook'`)
	s.at("2026-12-23 18:00")
	s.tick()
	late := s.round("chicken-cook")
	s.exec(`UPDATE routine_rounds SET due_at = $2 WHERE id = $1`, late, s.now.Add(10*time.Minute))
	s.at("2026-12-23 18:30")
	s.tick()
	before := len(s.mail.sent)
	done(s.admin, late, "120")
	s.at("2026-12-23 19:31")
	s.tick()
	if before == 0 || len(s.mail.sent) <= before || !strings.Contains(s.mail.sent[len(s.mail.sent)-1].Body, "Lowest reading of the latest batch 120") {
		t.Errorf("no email about the reading: %d then %d", before, len(s.mail.sent))
	}

	// Removing closes what was late, so My Day does not keep it for ever.
	s.at("2026-12-23 20:59")
	pause("chicken-cook", "removed")
	if n := s.count(`SELECT count(*) FROM routine_rounds WHERE status = 'open' AND report = ''`); n != 0 {
		t.Errorf("%d rounds left open by a removed routine", n)
	}

	// Times a running routine needs cannot be emptied.
	s.exec(`UPDATE routines SET status = 'active' WHERE key = 'shift-ready'`)
	if rec := s.post(s.owner, "/routines/settings", url.Values{"shifts": {""}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("shift times emptied under a running routine: %d", rec.Code)
	}

	// A named person who leaves does not take the work with them; line
	// ends count once; a file that is not UTF-8 is explained.
	s.only("store-round")
	s.exec(`UPDATE routines SET status = 'active', staff_id = $1 WHERE key = 'store-round'`, s.cookID)
	s.at("2026-12-23 21:01")
	s.tick()
	if strings.Contains(s.get(s.cashier, "/myday"), "Store and restroom round") {
		t.Error("a named person's round shows to others")
	}
	s.exec(`UPDATE staff SET status = 'inactive' WHERE id = $1`, s.cookID)
	if !strings.Contains(s.get(s.cashier, "/myday"), "Store and restroom round") {
		t.Error("the round of someone who left is hidden from the shift")
	}
	if rec := s.post(s.cashier, fmt.Sprintf("/rounds/%d/done", s.round("store-round")), url.Values{"note": {strings.Repeat("a\r\n", 450) + "\x00"}}); rec.Header().Get("Location") != "/myday?msg=round_done" {
		t.Errorf("a note with many lines: %d", rec.Code)
	}
	// Older Excel saves CSV in the Windows character set (#1427).
	if rec := s.upload(s.owner, "/routines/import", "file", []byte("title,how_often,steps\ncaf\xe9,daily,x\n"), nil); !strings.Contains(rec.Body.String(), "café") {
		t.Errorf("not UTF-8: %d", rec.Code)
	}

	// Only what the owner was shown is turned on.
	s.post(s.admin, "/routines/stage", url.Values{"package": {"restaurant"}}) // chicken-cook again
	shown := s.reviewed()
	s.importRoutines(s.admin, []byte("title,how_often,steps\nAdded later,daily,x\n"))
	s.post(s.owner, "/routines/approve", shown)
	if n := s.count(`SELECT count(*) FROM routines WHERE title = 'Added later' AND status = 'draft'`); n != 1 {
		t.Error("a routine the owner never saw was turned on")
	}
}

// What the safety review asked for: nobody has to invent a reading, an
// emergency needs one tap, and what a rule asks for is not dropped by
// accident.
func TestRoutineSafety(t *testing.T) {
	s := newStation(t, "e2e_routines_safety")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))

	// One tap, no typing, straight to the steps, people first.
	page := s.get(s.cashier, "/myday")
	for _, want := range []string{"Emergency? Tap once", ">Fire</button>", ">Smell of gas</button>", ">Something unsafe</button>"} {
		if !strings.Contains(page, want) {
			t.Errorf("My Day lacks %q", want)
		}
	}
	rec := s.post(s.cashier, "/rounds/report", url.Values{"event": {"fire"}, "token": {strings.Repeat("a", 33)}})
	if body := s.get(s.cashier, rec.Header().Get("Location")); !strings.Contains(body, "Get everyone out now") || strings.Contains(body, `type="file"`) {
		t.Errorf("one tap for a fire led to %s", rec.Header().Get("Location"))
	}
	if rec := s.post(s.cashier, "/rounds/report", url.Values{"event": {"customer_complaint"}, "token": {strings.Repeat("b", 33)}}); rec.Header().Get("Location") != "/myday?err=report_text" {
		t.Errorf("a complaint with no words: %s", rec.Header().Get("Location"))
	}
	s.exec(`DELETE FROM routine_rounds`)

	// "Not possible" is an answer, is flagged, and reaches a manager.
	s.only("chicken-cook")
	s.at("2026-12-23 14:01")
	s.tick()
	id := s.round("chicken-cook")
	path := fmt.Sprintf("/rounds/%d", id)
	if rec := s.post(s.owner, path+"/done", url.Values{"proof0": {"170"}, "why0": {"none cooked"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a reading and a reason together: %d", rec.Code)
	}
	if rec := s.post(s.owner, path+"/done", url.Values{"why0": {"Nothing cooked yet"}}); rec.Header().Get("Location") != "/myday?msg=round_flagged" {
		t.Fatalf("not possible: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if n := s.count(`SELECT count(*) FROM routine_rounds WHERE id = $1 AND out_of_range AND readings->0->>'why' = 'Nothing cooked yet' AND readings->0->'value' IS NULL`, id); n != 1 {
		t.Error("the reason was not kept, or a value was made up")
	}
	s.tick()
	if len(s.mail.sent) == 0 || !strings.Contains(s.mail.sent[0].Body, "not possible, Nothing cooked yet") {
		t.Errorf("managers were not told: %+v", s.mail.sent)
	}

	// Turning off what a rule asks for takes the owner, and a second thought.
	rid := s.count(`SELECT id FROM routines WHERE key = 'chicken-cook'`)
	off := func(acct domain.Account, sure string) int {
		s.post(acct, fmt.Sprintf("/routines/%d/status", rid), url.Values{"status": {"paused"}, "sure": {sure}})
		return s.count(`SELECT count(*) FROM routines WHERE id = $1 AND status = 'active'`, rid)
	}
	if off(s.admin, "1") != 1 || off(s.owner, "") != 1 || off(s.owner, "1") != 0 {
		t.Error("a required routine was turned off too easily, or not at all")
	}

	// The owner's summary goes out once a day, in business time, and names
	// nobody.
	s.exec(`UPDATE routines SET status = 'active', made_until = $1 WHERE key IN ('store-round', 'chicken-cook')`, s.now)
	s.mail.sent = nil
	s.at("2026-12-24 06:50")
	s.tick()
	summaries := func() (n int, body string) {
		for _, m := range s.mail.sent {
			if strings.Contains(m.Subject, "rounds done on") {
				n, body = n+1, m.Body
			}
		}
		return n, body
	}
	if n, _ := summaries(); n != 0 {
		t.Error("summary before 7")
	}
	s.at("2026-12-24 07:00")
	s.tick()
	s.tick()
	n, body := summaries()
	if n != 2 || !strings.Contains(body, "Wednesday, December 23") || !strings.Contains(body, "could not be checked (1)") {
		t.Errorf("%d summaries: %s", n, body)
	}

	// The set follows the place, and says what is law and what is advice.
	page = s.get(s.owner, "/routines")
	for _, want := range []string{"LAC 51:XXIII.1307", "Law applies", "Recommended", "Alcohol and tobacco seller permits", "Bossier City changed its Sunday rule on 2 July 2024"} {
		if !strings.Contains(page, want) {
			t.Errorf("routines page lacks %q", want)
		}
	}
	s.exec(`UPDATE routines SET status = 'active' WHERE key IN ('restroom-deep', 'floor-care')`)
	page = s.get(s.owner, "/routines/workload?plan=1&c0=1&l0=1&k0=1&c1=1&l1=1&k1=1&c2=1&free=40")
	for _, want := range []string{"22:00 to 06:00", "takes the only person away from the counter", "Try these times"} {
		if !strings.Contains(page, want) {
			t.Errorf("workload page lacks %q", want)
		}
	}
	if body := s.get(s.cook, "/routines/workload"); strings.Contains(body, "Can your crew") {
		t.Error("staff can see planning")
	}
}

// Every defect the second independent review proved (#1405).
func TestRoutineReviewTwo(t *testing.T) {
	s := newStation(t, "e2e_routines_review2")
	s.open()
	tok := func(c string) string { return strings.Repeat(c, 33) }

	// Nobody clocked in, and work that belongs to another job: whoever
	// reports it still gets the steps. Someone else does not.
	for i, ev := range []string{"gas_smell", "power_outage", "severe_weather"} {
		rec := s.post(s.cashier, "/rounds/report", url.Values{"event": {ev}, "what": {"x"}, "token": {tok(string(rune('a' + i)))}})
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/rounds/") || !strings.Contains(s.get(s.cashier, loc), "rd-steps") {
			t.Errorf("%s: the reporter was sent to %s without steps", ev, loc)
		}
	}
	if !strings.Contains(s.get(s.cashier, "/myday"), "leave the building first") {
		t.Error("the buttons do not say to leave first")
	}
	s.exec(`DELETE FROM routine_rounds`)

	// An admin cannot hollow out a required check; an owner must be sure.
	rid := s.count(`SELECT id FROM routines WHERE key = 'cooler-temps'`)
	edit := func(acct domain.Account, how, priority, sure string) int {
		var steps string
		if err := s.pool.QueryRow(s.ctx, `SELECT string_agg(v, E'\n' ORDER BY o) FROM routines, jsonb_array_elements_text(steps) WITH ORDINALITY x(v, o) WHERE id = $1`, rid).Scan(&steps); err != nil {
			t.Fatal(err)
		}
		return s.post(acct, fmt.Sprintf("/routines/%d/edit", rid), url.Values{"title": {"Coolers"}, "role": {"Shift lead"}, "location": {"Coolers"},
			"priority": {priority}, "how_often": {how}, "due_minutes": {"30"}, "steps": {steps}, "sure": {sure}}).Code
	}
	if edit(s.admin, "on inspection_visit", "critical", "1") != 422 || edit(s.admin, "every 12 hours", "critical", "1") != 422 ||
		edit(s.admin, "every 4 hours", "low", "1") != 422 || edit(s.owner, "every 12 hours", "critical", "") != 422 {
		t.Error("a required check was weakened too easily")
	}
	if c := edit(s.admin, "every 2 hours", "critical", ""); c != http.StatusSeeOther {
		t.Errorf("an admin may make it stricter: %d", c)
	}
	if c := edit(s.owner, "every 12 hours", "critical", "1"); c != http.StatusSeeOther {
		t.Errorf("an owner who is sure: %d", c)
	}
	if !strings.Contains(s.get(s.owner, "/routines"), "yours comes less often") {
		t.Error("the page does not say the check was made weaker")
	}
	if rec := s.post(s.admin, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {"10:00"}, "close": {"10:15"}}); rec.Code != 422 {
		t.Errorf("an admin cut the kitchen checks by its hours: %d", rec.Code)
	}

	// Hiding it, moving it to a useless hour, or shuffling the steps is
	// weakening too.
	raw := func(key string, change url.Values) int {
		var id, due int
		var title, role, loc, prio, how, steps string
		if err := s.pool.QueryRow(s.ctx, `SELECT id, title, role, location, priority, cadence, due_minutes, (SELECT string_agg(v, E'\n' ORDER BY o) FROM jsonb_array_elements_text(steps) WITH ORDINALITY x(v, o)) FROM routines WHERE key = $1`, key).Scan(&id, &title, &role, &loc, &prio, &how, &due, &steps); err != nil {
			t.Fatal(err)
		}
		form := url.Values{"title": {title}, "role": {role}, "location": {loc}, "priority": {prio}, "how_often": {how}, "due_minutes": {fmt.Sprint(due)}, "steps": {steps}}
		if s.count(`SELECT count(*) FROM routines WHERE id = $1 AND approval`, id) == 1 {
			form.Set("approval", "1")
		}
		for k, v := range change {
			form[k] = v
		}
		if v := form.Get("steps"); v == "reversed" {
			l := strings.Split(steps, "\n")
			slices.Reverse(l)
			form.Set("steps", strings.Join(l, "\n"))
		} else if v == "more" {
			form.Set("steps", steps+"\nTell Maria")
		}
		return s.post(s.admin, fmt.Sprintf("/routines/%d/edit", id), form).Code
	}
	for _, c := range []struct {
		key    string
		change url.Values
		want   int
	}{
		{"chicken-cook", url.Values{"role": {"Owner"}}, 422}, {"alcohol-hours", url.Values{"how_often": {"daily at 12:00"}}, 422},
		{"gas-smell", url.Values{"steps": {"reversed"}}, 422}, {"chicken-cook", url.Values{"staff": {fmt.Sprint(s.cookID)}}, 422},
		{"gas-smell", url.Values{"steps": {"more"}}, 303}, {"chicken-cook", nil, 303},
	} {
		if got := raw(c.key, c.change); got != c.want {
			t.Errorf("%s %v: %d, want %d", c.key, c.change, got, c.want)
		}
	}

	// Someone signed in with a PIN has no user account.
	pin := s.cashier
	pin.User = domain.User{}
	pin.StoreStaffID = s.cashierID
	if rec := s.post(pin, "/rounds/report", url.Values{"event": {"gas_smell"}, "token": {tok("z")}}); !strings.Contains(s.get(pin, rec.Header().Get("Location")), "rd-steps") {
		t.Errorf("a PIN sign-in got no steps: %s", rec.Header().Get("Location"))
	}
	s.exec(`DELETE FROM routine_rounds`)

	// Another place's set never takes a reason away.
	s.post(s.admin, "/routines/site", url.Values{"night": {"night_two"}, "has": {"fuel", "tanks", "kitchen", "hood", "tobacco"}})
	s.post(s.admin, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
	if s.count(`SELECT count(*) FROM routines WHERE key = 'food-certificates' AND basis = 'law' AND source LIKE 'R.S.%'`) != 1 {
		t.Error("preparing for another place took the legal reason away")
	}
	s.site()

	// Preparing again fills in why a routine exists and leaves the rest.
	s.exec(`UPDATE routines SET basis = 'advice', source = '', title = 'Mine' WHERE key = 'ust-30-day'`)
	s.post(s.owner, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
	if s.count(`SELECT count(*) FROM routines WHERE key = 'ust-30-day' AND basis = 'law' AND source <> '' AND title = 'Mine'`) != 1 {
		t.Error("an older routine was not given its reason")
	}
	s.exec(`UPDATE routines SET status = 'removed' WHERE key = 'door-lock-check'`)
	s.post(s.owner, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
	s.post(s.admin, "/routines/discard", nil)
	if s.count(`SELECT count(*) FROM routines WHERE status = 'draft'`) != 1 {
		t.Error("an admin threw out a required draft")
	}

	// The summary: only what fell due, with its date, and a failed email is
	// tried again for that person alone.
	s.exec(`UPDATE routines SET status = 'paused' WHERE status = 'active' AND key <> 'fuel-annual-tests'`)
	s.exec(`INSERT INTO routine_rounds (workspace_id, routine_id, occurs_at, due_at, title, category, department, role, priority, steps, proof, approval, basis)
		SELECT workspace_id, id, '2026-12-23 15:00Z', '2027-01-06 15:00Z', title, category, department, role, priority, steps, proof, approval, basis FROM routines WHERE key = 'fuel-annual-tests'`)
	due := func() int {
		n := 0
		for _, m := range s.mail.sent {
			if strings.Contains(m.Body, "Not done, and needed") {
				n++
			}
		}
		return n
	}
	s.mail.sent = nil
	s.at("2026-12-24 08:00")
	s.tick()
	if due() != 0 {
		t.Error("work due next month was called not done")
	}
	s.mail.sent, s.mail.fail = nil, true
	s.at("2027-01-07 08:00")
	s.tick()
	s.tick()
	tried := due()
	s.mail.fail = false
	s.at("2027-01-07 08:16")
	s.tick()
	s.tick()
	if got := due(); got != tried+2 {
		t.Errorf("after the failure %d summaries, %d tried before", got, tried)
	}
	if last := s.mail.sent[len(s.mail.sent)-1].Body; !strings.Contains(last, "due 9:00 AM") {
		t.Errorf("no due time: %s", last)
	}
}

// What the third independent review proved, on the release as a whole.
func TestRoutineReviewThree(t *testing.T) {
	s := newStation(t, "e2e_routines_review3")

	// Damaged spreadsheets are refused, never read with a guess.
	csv := func(text string) string {
		return s.upload(s.owner, "/routines/import", "file", []byte(text), nil).Body.String()
	}
	for text, want := range map[string]string{
		"title,how_often,steps\nX,weekly on mon,thu at 10:00,Do it\n":      "more cells than headings",
		"title,how_often,steps,colour\nX,daily at 10:00,Do it,red\n":       "not one of ours",
		"title,how_often,steps,title\nX,daily at 10:00,Do it,Y\n":          "is there twice",
		"title,how_often,steps,approval\nX,daily at 10:00,Do it,perhaps\n": "should be yes or no",
	} {
		if body := html.UnescapeString(csv(text)); !strings.Contains(body, want) {
			t.Errorf("%q was not refused with %q", text, want)
		}
	}
	if s.count(`SELECT count(*) FROM routines`) != 0 {
		t.Fatal("a damaged file left routines behind")
	}

	// Nothing runs until somebody has said who works at night.
	s.site()
	s.post(s.owner, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {"06:00"}, "close": {"22:00"}})
	s.post(s.owner, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
	s.exec(`UPDATE routine_settings SET features = array_remove(features, 'night_two')`)
	if rec := s.post(s.owner, "/routines/approve", s.reviewed()); rec.Code != 422 {
		t.Errorf("approved with nobody named for the night: %d", rec.Code)
	}
	s.site()

	// An owner approves what they read, not what an admin changed since.
	seen := s.reviewed()
	s.exec(`UPDATE routines SET steps = '["Something else"]' WHERE key = 'store-round'`)
	if rec := s.post(s.owner, "/routines/approve", seen); rec.Code != 422 || s.count(`SELECT count(*) FROM routines WHERE status = 'active'`) != 0 {
		t.Errorf("turned on text the owner never saw: %d", rec.Code)
	}
	if rec := s.post(s.owner, "/routines/approve", s.reviewed()); rec.Code != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}

	// A cook who forgot to clock out days ago, or never came, hides nothing.
	s.only("chicken-cook")
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2), ($3, $4)`, s.cookID, s.now.Add(-72*time.Hour), s.cashierID, s.now.Add(-time.Hour))
	s.tick()
	s.at("2026-12-23 14:01")
	s.tick()
	id := s.round("chicken-cook")
	if !strings.Contains(s.get(s.cashier, "/myday"), "Hourly chicken check") {
		t.Error("an old punch hides the check from the person who is here")
	}
	s.exec(`INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, published_at) SELECT workspace_id, id, $2::timestamptz, $2::timestamptz + interval '8 hours', $2::timestamptz FROM staff WHERE id = $1`, s.cookID, s.now.Add(-time.Hour))
	if !strings.Contains(s.get(s.cashier, "/myday"), "Hourly chicken check") {
		t.Error("a no-show hides the check")
	}
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) SELECT $1, $2 WHERE NOT EXISTS (SELECT 1 FROM time_entries WHERE staff_id = $1 AND clock_out IS NULL)`, s.cookID, s.now)
	s.exec(`UPDATE time_entries SET clock_in = $2 WHERE staff_id = $1`, s.cookID, s.now.Add(-time.Hour))
	if strings.Contains(s.get(s.cashier, "/myday"), "Hourly chicken check") {
		t.Error("with the cook here it is the cook's")
	}
	s.exec(`UPDATE routine_rounds SET due_at = $2 WHERE id = $1`, id, s.now.Add(-time.Minute))
	if !strings.Contains(s.get(s.cashier, "/myday"), "Hourly chicken check") {
		t.Error("late and critical: whoever is here must see it")
	}

	// A reported emergency is emailed at once and once, without what the
	// person wrote. With mail down it is not tried every minute.
	s.exec(`UPDATE routine_rounds SET alerted_at = now()`)
	s.exec(`UPDATE routines SET status = 'active' WHERE key IN ('illness', 'fuel-spill')`)
	tok := func(c string) url.Values {
		return url.Values{"event": {"illness"}, "what": {"Sam has a fever"}, "token": {strings.Repeat(c, 33)}}
	}
	reported := func() (n int) {
		for _, m := range s.mail.sent {
			if strings.HasSuffix(m.Subject, "reported") {
				n++
				if strings.Contains(m.Body, "Sam") {
					t.Error("the email names a sick person")
				}
			}
		}
		return n
	}
	s.mail.sent, s.mail.fail = nil, true
	loc := s.post(s.cashier, "/rounds/report", tok("a")).Header().Get("Location")
	tries := s.mail.tries
	for range 4 {
		s.tick()
	}
	if got := s.mail.tries - tries; got != 2 {
		t.Errorf("%d tries in one minute with mail down, want one for each manager", got)
	}
	s.mail.fail = false
	s.now = s.now.Add(rounds.AlertRetry)
	s.tick()
	s.tick()
	if n := reported(); n != 2 {
		t.Errorf("%d emails about the report, want one for each manager", n)
	}

	// The same page used again after it was dealt with is a new event.
	if again := s.post(s.cashier, "/rounds/report", tok("a")).Header().Get("Location"); again != loc+"?joined=1" {
		t.Errorf("a second tap led to %s, not %s", again, loc)
	}
	s.post(s.cashier, loc+"/done", url.Values{"proof0": {"Went home"}})
	s.now = s.now.Add(5 * time.Hour)
	if again := s.post(s.cashier, "/rounds/report", tok("a")).Header().Get("Location"); again == loc || !strings.HasPrefix(again, "/rounds/") {
		t.Errorf("a second event was swallowed: %s", again)
	}

	// Dealt with, it is private.
	s.exec(`UPDATE time_entries SET clock_in = $1`, s.now.Add(-time.Hour))
	if body := s.get(s.cook, loc); strings.Contains(body, "fever") {
		t.Error("a colleague can read a closed illness report")
	}
	if !strings.Contains(s.get(s.cashier, loc), "fever") || !strings.Contains(s.get(s.admin, loc), "fever") {
		t.Error("the reporter and managers must still read it")
	}

	// Turning on what is on changes nothing.
	was := s.count(`SELECT extract(epoch FROM made_until)::bigint FROM routines WHERE key = 'chicken-cook'`)
	s.now = s.now.Add(time.Hour)
	s.post(s.owner, fmt.Sprintf("/routines/%d/status", s.count(`SELECT id FROM routines WHERE key = 'chicken-cook'`)), url.Values{"status": {"active"}})
	if s.count(`SELECT extract(epoch FROM made_until)::bigint FROM routines WHERE key = 'chicken-cook'`) != was {
		t.Error("turning it on again skipped a round")
	}
}

// What the final review proved about a clerk who is alone at night.
func TestRoutineReviewFour(t *testing.T) {
	s := newStation(t, "e2e_routines_review4")
	night := func(who string) {
		t.Helper()
		form := url.Values{"place": {"us-la-bossier-city"}, "night": {who}}
		for f := range routines.Features {
			form.Add("has", f)
		}
		if rec := s.post(s.owner, "/routines/site", form); rec.Code != http.StatusSeeOther {
			t.Fatalf("site: %d", rec.Code)
		}
	}
	times := func(open, close string) {
		s.post(s.owner, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {open}, "close": {close}})
	}
	stage := func(who domain.Account) int {
		return s.post(who, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}}).Code
	}
	cadence := func(key string) (c string) {
		if err := s.pool.QueryRow(s.ctx, `SELECT cadence FROM routines WHERE key = $1 AND status <> 'removed'`, key).Scan(&c); err != nil {
			t.Fatal(key, err)
		}
		return c
	}
	approve := func() int { return s.post(s.owner, "/routines/approve", s.reviewed()).Code }
	times("06:00", "22:00")
	night("night_two")
	stage(s.owner)
	s.exec(`UPDATE routines SET cadence = 'every 1 days at 01:30' WHERE key = 'beverage-clean'`) // the owner's own choice

	// Changing the answer to one person is not enough: the set must follow.
	night("night_one")
	if approve() != 422 {
		t.Fatal("a two-person set was turned on for one person alone")
	}
	stage(s.owner)
	if c := cadence("cooler-stock"); c != "every 1 days at 14:30" {
		t.Errorf("preparing again left the cooler at %s", c)
	}
	page := s.get(s.owner, "/routines")
	if approve() != 422 || !strings.Contains(page, "Not safe for one person at night (1)") || !strings.Contains(page, "at 01:30") {
		t.Error("the owner's own night time was not named, or was let through")
	}
	s.exec(`UPDATE routines SET cadence = 'every 1 days at 19:00', due_minutes = 170 WHERE key = 'beverage-clean'`)
	times("00:00", "00:00")
	if approve() != 422 {
		t.Error("one person alone was left with an open kitchen")
	}
	times("06:00", "22:00")
	if c := approve(); c != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", c, s.get(s.owner, "/routines"))
	}

	// Nor can it be undone afterwards, by an edit, new hours or switching
	// something back on.
	edit := func(who domain.Account, key, how string) int {
		var id int
		var title, role, prio, steps string
		if err := s.pool.QueryRow(s.ctx, `SELECT id, title, role, priority, (SELECT string_agg(v, E'\n' ORDER BY o) FROM jsonb_array_elements_text(steps) WITH ORDINALITY x(v, o)) FROM routines WHERE key = $1`, key).Scan(&id, &title, &role, &prio, &steps); err != nil {
			t.Fatal(err)
		}
		return s.post(who, fmt.Sprintf("/routines/%d/edit", id), url.Values{"title": {title}, "role": {role}, "priority": {prio}, "how_often": {how}, "due_minutes": {"60"}, "steps": {steps}, "sure": {"1"}}).Code
	}
	if edit(s.admin, "beverage-clean", "daily at 02:00") != 422 || edit(s.owner, "beverage-clean", "daily at 02:00") != 422 {
		t.Error("cleaning was moved into the night of a clerk who is alone")
	}
	if edit(s.admin, "beverage-clean", "daily at 18:00") != http.StatusSeeOther {
		t.Error("a safe time was refused")
	}
	times("00:00", "00:00")
	if s.count(`SELECT kitchen_to FROM routine_settings WHERE workspace_id = $1`, s.owner.Workspace.ID) != 22*60 {
		t.Error("the kitchen was opened all night with one person there")
	}
	s.exec(`UPDATE routines SET status = 'paused', cadence = 'every 1 days at 02:00' WHERE key = 'floor-care'`)
	if s.post(s.owner, fmt.Sprintf("/routines/%d/status", s.count(`SELECT id FROM routines WHERE key = 'floor-care'`)), url.Values{"status": {"active"}}).Code != 422 {
		t.Error("mopping at 2 was turned back on for one person")
	}

	// Two people again, while it runs: the lone clerk's checks go, and no
	// step speaks to the other crew. Someone who left does not stop it.
	left := s.count(`INSERT INTO staff (workspace_id, first_name, last_name, email, job_role, status) VALUES ($1, 'Old', 'Hand', 'old@example.com', 'Cashier', 'inactive') RETURNING id`, s.owner.Workspace.ID)
	s.exec(`UPDATE routines SET staff_id = $1 WHERE key = 'pump-security'`, left)
	night("night_two")
	if c := stage(s.owner); c != http.StatusSeeOther {
		t.Fatalf("prepare for two: %d", c)
	}
	if s.count(`SELECT count(*) FROM routines WHERE key IN ('night-check-in', 'night-setup') AND status = 'active'`) != 0 || s.count(`SELECT count(*) FROM routines WHERE key = 'pump-security' AND steps::text LIKE '%One of you stays%' AND steps::text NOT LIKE '%before they leave%' AND staff_id IS NULL`) != 1 {
		t.Error("two people kept the plan for one")
	}
	night("night_one")
	stage(s.owner)
	if s.count(`SELECT count(*) FROM routines WHERE steps::text LIKE '%One of you stays%'`) != 0 {
		t.Error("one person is told that one of them stays at the counter")
	}
	// Back to one person: the check-ins wait for the owner's yes and run.
	if n := s.count(`SELECT count(*) FROM routines WHERE key IN ('night-check-in', 'night-setup') AND status = 'draft'`); n != 2 || !strings.Contains(s.get(s.owner, "/routines"), "Waiting for the owner") {
		t.Errorf("%d of the lone clerk's checks came back, want 2", n)
	}
	if c := approve(); c != http.StatusSeeOther {
		t.Fatalf("approve again: %d", c)
	}
	// Closed and open again: the night checks are back as they were.
	cooler, doors := cadence("cooler-temps"), cadence("door-lock-check")
	s.exec(`UPDATE routines SET status = 'active' WHERE key IN ('cooler-temps', 'door-lock-check') AND status <> 'removed'`)
	night("night_closed")
	stage(s.owner)
	if cadence("cooler-temps") == cooler || cadence("door-lock-check") == doors {
		t.Error("a closed store still has checks at night")
	}
	night("night_one")
	stage(s.owner)
	if a, b := cadence("cooler-temps"), cadence("door-lock-check"); a != cooler || b != doors {
		t.Errorf("open again, the night checks are %s and %s, want %s and %s", a, b, cooler, doors)
	}
	if c := approve(); c != http.StatusSeeOther {
		t.Fatalf("approve after closing: %d", c)
	}
	for _, key := range []string{"night-check-in", "night-setup", "alcohol-hours", "store-round-night"} {
		if s.count(`SELECT count(*) FROM routines WHERE status = 'active' AND key = '`+key+`'`) != 1 {
			t.Errorf("%s does not run for the clerk who is alone", key)
		}
	}

	// Another place means another set of rules, so the answer alone is not
	// enough there either.
	s.exec(`INSERT INTO routines (workspace_id, key, title, category, department, role, priority, cadence, due_minutes, steps) VALUES ($1, 'own:x', 'X', 'store', 'store', 'Cashier', 'low', 'every 1 days at 09:00', 30, '["x"]')`, s.owner.Workspace.ID)
	parish := url.Values{"place": {"us-la-bossier-parish"}, "night": {"night_one"}}
	for f := range routines.Features {
		parish.Add("has", f)
	}
	s.post(s.owner, "/routines/site", parish)
	if approve() != 422 || !strings.Contains(s.get(s.owner, "/routines"), "answers about the store changed") {
		t.Error("a set for the city was turned on in the parish")
	}
	night("night_one")

	// A missed check-in is told at once, whatever was emailed before.
	s.only("cooler-temps", "night-check-in", "tax-calendar")
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now)
	s.exec(`UPDATE routines SET made_until = $1 WHERE status = 'active'`, s.now)
	s.at("2026-12-24 00:01")
	s.exec(`UPDATE time_entries SET clock_in = $1`, s.now.Add(-time.Hour))
	s.tick()
	s.at("2026-12-24 01:01")
	s.tick() // the cooler check is late: that is this hour's email
	s.mail.sent = nil
	s.at("2026-12-24 01:16")
	s.tick()
	s.tick()
	if len(s.mail.sent) != 2 || !strings.Contains(s.mail.sent[0].Subject, "night clerk has not checked in") || !strings.Contains(s.mail.sent[0].Body, "Call the store now") {
		t.Errorf("a missed check-in: %+v", s.mail.sent)
	}

	// Late and critical shows to whoever is here, but not the owner's work.
	s.exec(`INSERT INTO routine_rounds (workspace_id, routine_id, occurs_at, due_at, title, category, department, role, priority, steps, proof, approval)
		SELECT workspace_id, id, $1::timestamptz - interval '2 days', $1::timestamptz - interval '1 day', title, category, department, role, 'critical', steps, proof, approval FROM routines WHERE key = 'tax-calendar'`, s.now)
	if p := s.get(s.cashier, "/myday"); strings.Contains(p, "Check tax filings") || !strings.Contains(p, "cooler and freezer") {
		t.Error("late work: the owner's was shown, or the cooler's was not")
	}

	// A bad reading on something reported still reaches the managers.
	s.exec(`UPDATE routines SET status = 'active' WHERE key = 'power-outage' AND status <> 'removed'`)
	loc := s.post(s.cashier, "/rounds/report", url.Values{"event": {"power_outage"}, "what": {"dark"}, "token": {strings.Repeat("p", 33)}}).Header().Get("Location")
	s.tick()
	s.mail.sent = nil
	s.post(s.cashier, loc+"/done", url.Values{"proof0": {"01:20 to 01:40"}, "proof1": {"58"}})
	s.now = s.now.Add(time.Hour)
	s.tick()
	if len(s.mail.sent) == 0 || !strings.Contains(s.mail.sent[0].Body, "58, outside its limit") {
		t.Errorf("warm food after an outage was not told: %+v", s.mail.sent)
	}

	// The same page ten minutes on is a new emergency, even if the first is
	// still open.
	s.exec(`UPDATE routines SET status = 'active' WHERE key = 'medical' AND status <> 'removed'`)
	report := func() string {
		return s.post(s.cashier, "/rounds/report", url.Values{"event": {"medical"}, "token": {strings.Repeat("m", 33)}}).Header().Get("Location")
	}
	first := report()
	if again := report(); again != first+"?joined=1" {
		t.Error("a double tap made two")
	}
	s.now = s.now.Add(11 * time.Minute)
	if again := report(); again == first || !strings.HasPrefix(again, "/rounds/") {
		t.Errorf("a second emergency led to %s", again)
	}
	if !strings.Contains(s.get(s.cashier, first), "Call 911 now") {
		t.Error("the medical steps do not start with 911")
	}

	// Closing at night drops the night rounds. While they run, only the
	// owner may do that.
	s.exec(`UPDATE routines SET status = 'active' WHERE key = 'store-round-night' AND status <> 'removed'`)
	night("night_closed")
	if stage(s.admin) != 422 {
		t.Error("an admin changed what is running")
	}
	stage(s.owner)
	if n := s.count(`SELECT count(*) FROM routines WHERE key = 'store-round-night' AND status = 'active'`); n != 0 {
		t.Error("a closed store still gets night rounds")
	}
	if n := s.count(`SELECT count(*) FROM routines WHERE status = 'active' AND (key IN ('night-check-in', 'alcohol-hours') OR key = 'cooler-temps' AND cadence = 'every 4 hours')`); n != 0 {
		t.Errorf("%d checks still wait for a clerk who is not there", n)
	}
}
