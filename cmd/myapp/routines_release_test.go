package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/routines"
)

// Tests for the five release blockers of routines (#1419).

const notHelpPage = "In danger? Get safe and call 911 first. This button only shows the steps. It does not call for help."

// picky fails or hangs for chosen addresses.
type picky struct {
	mu         sync.Mutex
	sent       []mail.Message
	fail, hang map[string]bool
	unsure     map[string]bool // taken by the server, which never said so
	tries      map[string]int
	tried      []mail.Message
	during     func() // runs once, while an email is being sent
}

func (p *picky) Send(ctx context.Context, m mail.Message) error {
	p.mu.Lock()
	fail, hang, unsure := p.fail[m.To], p.hang[m.To], p.unsure[m.To]
	p.tries[m.To]++
	p.tried = append(p.tried, m)
	if p.during != nil {
		p.during()
		p.during = nil
	}
	p.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if unsure {
		return fmt.Errorf("smtp send: %w", mail.ErrUnconfirmed)
	}
	if fail {
		return fmt.Errorf("refused")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, m)
	return nil
}

func (p *picky) to(addr string) (out []mail.Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.sent {
		if m.To == addr {
			out = append(out, m)
		}
	}
	return out
}

func (s *station) picky() *picky {
	p := &picky{fail: map[string]bool{}, hang: map[string]bool{}, tries: map[string]int{}}
	s.worker.Mail = p
	return p
}

var reportToken = 0

func (s *station) report(who domain.Account, event, what string) string {
	reportToken++
	return s.post(who, "/rounds/report", url.Values{"event": {event}, "what": {what}, "token": {fmt.Sprintf("%032d", reportToken)}}).Header().Get("Location")
}

func (s *station) nightCrew(who, shifts, open, close, cook string) {
	s.t.Helper()
	form := url.Values{"place": {"us-la-bossier-city"}, "night": {who}}
	for f := range routines.Features {
		form.Add("has", f)
	}
	s.post(s.owner, "/routines/site", form)
	if rec := s.post(s.owner, "/routines/settings", url.Values{"shifts": {shifts}, "open": {open}, "close": {close}, "cook": {cook}}); rec.Code != http.StatusSeeOther {
		s.t.Fatalf("times: %d %s", rec.Code, rec.Body)
	}
	s.post(s.owner, "/routines/stage", url.Values{"package": {"gas-station-kitchen-24h"}})
}

func TestEmergencyEmailIsNotACallForHelp(t *testing.T) {
	s := newStation(t, "e2e_routines_not_help")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))

	page := s.get(s.cashier, "/myday")
	if strings.Count(page, notHelpPage) != 2 {
		t.Error("the buttons and the form must both say that they do not call for help")
	}

	// Ordinary work, critical or not, is no emergency.
	for _, ev := range []string{"delivery", "cold_delivery", "fuel_delivery", "equipment_failure", "low_stock", "customer_complaint", "inspection_visit"} {
		if loc := s.report(s.cashier, ev, "x"); !strings.HasPrefix(loc, "/rounds/") {
			t.Fatalf("%s: %s", ev, loc)
		} else if strings.Contains(s.get(s.cashier, loc), "does not call for help") {
			t.Errorf("%s is shown as an emergency", ev)
		}
	}
	s.tick()
	if len(s.mail.sent) != 0 {
		t.Fatalf("ordinary work sent the emergency email: %s", s.mail.sent[0].Subject)
	}

	// Several in one minute: one email, the most serious first, all in it.
	for _, ev := range slices.Backward(routines.Emergencies) {
		s.now = s.now.Add(time.Second)
		loc := s.report(s.cashier, ev, "x")
		if body := s.get(s.cashier, loc); !strings.Contains(body, "In danger? Get safe and call 911 first. This page only shows the steps. It does not call for help.") {
			t.Errorf("the steps for %s do not say so", ev)
		}
	}
	s.tick()
	s.tick()
	if len(s.mail.sent) != 2 {
		t.Fatalf("%d emails, want one for each manager", len(s.mail.sent))
	}
	m := s.mail.sent[0]
	if !strings.HasPrefix(m.Body, "This is not a call for help. If anyone may be in danger, call 911 first, then the store.\n") {
		t.Errorf("the email starts with %q", m.Body[:80])
	}
	if want := fmt.Sprintf(": Fire and %d more reported", len(routines.Emergencies)-1); !strings.HasSuffix(m.Subject, want) {
		t.Errorf("subject %q", m.Subject)
	}
	if n := strings.Count(m.Body, "/rounds/"); n != len(routines.Emergencies) {
		t.Errorf("%d of %d emergencies in the body", n, len(routines.Emergencies))
	}
}

func TestOnlyFailedEmergencyEmailsAreSentAgain(t *testing.T) {
	s := newStation(t, "e2e_routines_resend")
	s.open()
	p := s.picky()
	p.fail["owner@example.com"] = true
	s.report(s.owner, "fire", "")
	s.tick()
	s.tick()
	if len(p.to("admin@example.com")) != 1 || p.tries["owner@example.com"] != 1 {
		t.Fatalf("first try: %v", p.tries)
	}
	s.now = s.now.Add(time.Minute)
	s.tick() // again, and it fails again: now it waits longer
	s.now = s.now.Add(time.Minute)
	s.tick()
	if p.tries["owner@example.com"] != 2 {
		t.Errorf("%d tries after two minutes, want 2", p.tries["owner@example.com"])
	}
	p.fail["owner@example.com"] = false
	s.now = s.now.Add(time.Minute)
	s.tick()
	s.now = s.now.Add(time.Hour)
	s.exec(`UPDATE routine_rounds SET alerted_at = now()`)
	s.tick()
	if a, o := len(p.to("admin@example.com")), len(p.to("owner@example.com")); a != 1 || o != 1 {
		t.Errorf("admin got %d and owner %d, want 1 each", a, o)
	}

	// With everything down, a new emergency still goes out at once.
	p.fail["owner@example.com"], p.fail["admin@example.com"] = true, true
	s.report(s.owner, "medical", "")
	s.tick()
	p.fail = map[string]bool{}
	s.now = s.now.Add(20 * time.Second)
	s.report(s.owner, "gas_smell", "")
	s.tick()
	if got := p.to("admin@example.com"); len(got) != 2 || !strings.Contains(got[1].Subject, "Smell of gas reported") {
		t.Errorf("a new emergency waited for an old failure: %d emails", len(got))
	}
	s.tick()
	if got := p.to("admin@example.com"); len(got) != 3 || !strings.Contains(got[2].Subject, "Medical") {
		t.Errorf("the one that failed was lost: %d emails", len(got))
	}

	// Nor does one reported while the failing email was being sent.
	p.fail["owner@example.com"], p.fail["admin@example.com"] = true, true
	s.report(s.owner, "power_outage", "x")
	p.during = func() {
		s.now = s.now.Add(5 * time.Second)
		s.report(s.owner, "illness", "x")
		s.now = s.now.Add(15 * time.Second)
	}
	s.tick()
	p.fail = map[string]bool{}
	s.tick()
	if got := p.to("admin@example.com"); len(got) != 4 || !strings.Contains(got[3].Subject, "ill reported") {
		t.Errorf("one reported during a failing send waited: %d emails", len(got))
	}
	s.tick()

	// Someone who turned these emails off meanwhile gets no late copy.
	p.fail["admin@example.com"] = true
	s.report(s.owner, "fuel_spill", "")
	s.tick()
	p.fail = map[string]bool{}
	s.exec(`INSERT INTO digest_prefs (workspace_id, user_id, tasks) VALUES ($1, $2, false)`, s.owner.Workspace.ID, s.admin.User.ID)
	s.now = s.now.Add(10 * time.Minute)
	s.tick()
	if n := len(p.to("admin@example.com")); n != 5 {
		t.Errorf("%d emails to somebody who turned them off", n)
	}
}

// A mail server that hangs costs one business one short wait, and every
// round is made before any email goes out.
func TestHungMailServerDelaysNobody(t *testing.T) {
	s := newStation(t, "e2e_routines_hung")
	s.second(t)
	s.open()
	s.only("fire", "store-round", "zebra-main")
	p := s.picky()
	p.hang["owner@example.com"], p.hang["admin@example.com"] = true, true
	s.worker.SendLimit = 200 * time.Millisecond
	s.report(s.owner, "fire", "")
	s.exec(`INSERT INTO routine_rounds (workspace_id, routine_id, occurs_at, due_at, title, category, department, role, priority, steps, proof, approval, basis)
		SELECT workspace_id, id, $1::timestamptz - interval '127 minutes', $1::timestamptz - interval '67 minutes', title, category, department, role, 'critical', steps, proof, approval, basis FROM routines WHERE key = 'zebra-main'`, s.now)
	done := make(chan time.Duration, 1)
	go func() {
		from := time.Now()
		_, _ = s.worker.RunOnce(s.ctx)
		done <- time.Since(from)
	}()
	select {
	case took := <-done:
		if took > 3*time.Second {
			t.Errorf("took %s", took)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("one hung mail server stopped the worker")
	}
	if len(p.to("stranger@example.com")) != 1 {
		t.Error("the other business got no email")
	}
}

func TestLoneClerkGetsNoKitchenWork(t *testing.T) {
	s := newStation(t, "e2e_routines_lone_kitchen")
	approve := func() int { return s.post(s.owner, "/routines/approve", s.reviewed()).Code }
	times := func(who domain.Account, close, cook string) int {
		return s.post(who, "/routines/settings", url.Values{"shifts": {"06:00, 14:00, 22:00"}, "open": {"06:00"}, "close": {close}, "cook": {cook}}).Code
	}
	const shifts = "06:00, 14:00, 22:00"
	s.nightCrew("night_one", shifts, "06:00", "23:00", "")
	page := s.get(s.owner, "/routines")
	if approve() != 422 || !strings.Contains(page, "onfirm under Your times that a cook stays until the kitchen is closed. It closes at 23:00") || !strings.Contains(page, `name="cook" value="1">`) {
		t.Fatal("turned on without asking who closes the kitchen at 23:00")
	}
	if times(s.admin, "23:00", "1") != 422 || approve() != 422 {
		t.Error("an admin confirmed it for the owner")
	}
	if times(s.owner, "23:00", "1") != 303 || !strings.Contains(s.get(s.owner, "/routines"), `name="cook" value="1" checked`) {
		t.Error("the owner's answer was not kept")
	}
	if c := approve(); c != 303 {
		t.Fatalf("approve: %d", c)
	}
	// Another closing time is another question. Nor can the tick just go.
	if times(s.owner, "23:30", "") != 422 || times(s.owner, "23:00", "") != 422 {
		t.Error("a running kitchen lost its cook")
	}
	if times(s.owner, "23:30", "1") != 303 || times(s.owner, "22:00", "") != 303 || times(s.owner, "23:00", "1") != 303 {
		t.Error("the owner could not change the hours")
	}

	// The clerk is alone from 22:00. The kitchen work is not theirs, on time
	// or late, by list or by link. A cook who stays has it.
	s.only("kitchen-temps", "kitchen-close", "illness", "power-outage")
	s.at("2026-12-23 21:50")
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now)
	s.exec(`UPDATE routines SET made_until = $1 WHERE status = 'active'`, s.now)
	kitchen := func(who domain.Account) bool {
		body := s.get(who, "/myday")
		return strings.Contains(body, "Kitchen temperature round") || strings.Contains(body, "Close and clean the kitchen")
	}
	s.at("2026-12-23 22:01")
	s.tick()
	id := s.round("kitchen-temps")
	if kitchen(s.cashier) || strings.Contains(s.get(s.cashier, fmt.Sprintf("/rounds/%d", id)), "rd-steps\">") {
		t.Error("the clerk who is alone was given kitchen work")
	}
	s.mail.sent = nil
	s.at("2026-12-23 23:01")
	s.tick()
	if kitchen(s.cashier) {
		t.Error("late or closing kitchen work was given to the clerk who is alone")
	}
	if len(s.mail.sent) != 2 || !strings.Contains(s.mail.sent[0].Body, "Kitchen temperature round: not done") {
		t.Errorf("managers were not told of the late kitchen check: %+v", s.mail.sent)
	}
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cookID, s.now.Add(-time.Hour))
	for _, job := range []string{"Kitchen staff", "Line cook"} {
		s.exec(`UPDATE staff SET job_role = $2 WHERE id = $1`, s.cookID, job)
		if !kitchen(s.cook) || kitchen(s.cashier) {
			t.Errorf("%s: the kitchen work is not with the cook alone", job)
		}
	}
	// An illness is filed under the kitchen, but its steps are for everyone.
	s.report(s.owner, "illness", "x")
	if !strings.Contains(s.get(s.cashier, "/myday"), "food made them ill") {
		t.Error("the clerk can't see a reported illness")
	}
	// By day it is shared as before.
	s.exec(`DELETE FROM time_entries WHERE staff_id = $1`, s.cookID)
	s.at("2026-12-24 08:01")
	s.exec(`UPDATE time_entries SET clock_in = $1`, s.now.Add(-time.Hour))
	s.tick()
	if !kitchen(s.cashier) {
		t.Error("by day, with no cook, nobody sees the kitchen check")
	}
}

func TestCheckInsFollowTheShiftTimes(t *testing.T) {
	s := newStation(t, "e2e_routines_checkins")
	s.nightCrew("night_one", "07:00, 19:00", "07:00", "19:00", "")
	page := s.get(s.owner, "/routines")
	for _, want := range []string{"Every 2 hours during the night shift", "Every day, 30 minutes before the night shift"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	s.exec(`UPDATE routines SET status = 'active', approved_at = $1, made_until = $1 WHERE key IN ('night-check-in', 'night-setup')`, s.now)
	// Fixed hours that leave part of this night out are refused.
	id := s.count(`SELECT id FROM routines WHERE key = 'night-check-in'`)
	var steps string
	if err := s.pool.QueryRow(s.ctx, `SELECT string_agg(v, E'\n' ORDER BY o) FROM routines, jsonb_array_elements_text(steps) WITH ORDINALITY x(v, o) WHERE id = $1`, id).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if rec := s.post(s.owner, fmt.Sprintf("/routines/%d/edit", id), url.Values{"title": {"Night clerk checks in"}, "role": {"anyone on shift"}, "priority": {"critical"},
		"how_often": {"every 2 hours 23:00-06:00"}, "due_minutes": {"15"}, "steps": {steps}, "sure": {"1"}}); rec.Code != 422 || !strings.Contains(rec.Body.String(), "do not cover the whole night shift, 19:00 to 07:00") {
		t.Errorf("check-ins that miss 19:00 to 23:00: %d", rec.Code)
	}
	made := func(key string) string {
		var out string
		if err := s.pool.QueryRow(s.ctx, `SELECT COALESCE(string_agg(to_char(occurs_at AT TIME ZONE 'America/Chicago', 'HH24:MI'), ' ' ORDER BY occurs_at), '') FROM routine_rounds d JOIN routines r ON r.id = d.routine_id WHERE r.key = $1`, key).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for range 19 * 6 {
		s.now = s.now.Add(10 * time.Minute)
		s.tick()
	}
	if got := made("night-check-in"); got != "20:00 22:00 00:00 02:00 04:00 06:00" {
		t.Errorf("check-ins at %s", got)
	}
	if got := made("night-setup"); got != "18:30" {
		t.Errorf("nobody leaves until the night clerk is here: at %s", got)
	}
}

func TestReloadedEmergencyJoinsTheFirst(t *testing.T) {
	s := newStation(t, "e2e_routines_join")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))
	first := s.report(s.cashier, "fire", "")
	s.tick()
	s.now = s.now.Add(5 * time.Minute)
	if again := s.report(s.cashier, "fire", "Fryer 2 is burning"); again != first+"?joined=1" {
		t.Errorf("the same fire led to %s and %s", first, again)
	}
	if !strings.Contains(s.get(s.cashier, first), "Fryer 2 is burning") {
		t.Error("what they wrote the second time was lost")
	}
	s.tick()
	if len(s.mail.sent) != 2 {
		t.Errorf("%d emails about one fire, want one for each manager", len(s.mail.sent))
	}
	// Other words, another person, another kind or later: a new one.
	if s.report(s.cashier, "fire", "The dumpster too") == first || s.report(s.owner, "fire", "") == first || s.report(s.cashier, "medical", "") == first {
		t.Error("another emergency was swallowed")
	}
	s.now = s.now.Add(20 * time.Minute)
	if s.report(s.cashier, "fire", "") == first {
		t.Error("a fire twenty minutes later was swallowed")
	}
	// One page left open, another kind of emergency.
	form := url.Values{"event": {"illness"}, "what": {"x"}, "token": {strings.Repeat("q", 32)}}
	a := s.post(s.cashier, "/rounds/report", form).Header().Get("Location")
	form.Set("event", "power_outage")
	if b := s.post(s.cashier, "/rounds/report", form).Header().Get("Location"); a == b {
		t.Error("a power outage led to the steps for an illness")
	}
}

func TestOwnerHearsThatNobodyIsEmailed(t *testing.T) {
	s := newStation(t, "e2e_routines_no_mail")
	const warn = "Nobody will get an email about an emergency."
	off := func(a domain.Account) {
		s.exec(`INSERT INTO digest_prefs (workspace_id, user_id, tasks) VALUES ($1, $2, false)`, s.owner.Workspace.ID, a.User.ID)
	}
	off(s.owner)
	if strings.Contains(s.get(s.owner, "/routines"), warn) {
		t.Error("warned though the admin gets them")
	}
	off(s.admin)
	if !strings.Contains(s.get(s.owner, "/routines"), warn) {
		t.Error("not warned that nobody gets emergency emails")
	}
}

func TestImportRefusesUnevenRows(t *testing.T) {
	s := newStation(t, "e2e_routines_uneven")
	for text, want := range map[string]string{
		"title,how_often,steps,priority\nX,daily at 10:00,Do it\n":             "it has 3 cells and there are 4 headings",
		"title,how_often,steps\nX,daily at 10:00,Do it,\n":                     "more cells than headings",
		"title,how_often,steps,\nX,daily at 10:00,Do it,x\n":                   "more cells than headings",
		"title,how_often,steps,location\nX,daily at 10:00,Do it\nY,daily,x,\n": "Row 2",
	} {
		body := html.UnescapeString(s.upload(s.owner, "/routines/import", "file", []byte(text), nil).Body.String())
		if !strings.Contains(body, want) {
			t.Errorf("%q was not refused with %q", text, want)
		}
	}
	if s.count(`SELECT count(*) FROM routines`) != 0 {
		t.Error("an uneven file left routines behind")
	}
}

// Back brings the same form, and its token, back for something else.
func TestSameFormOtherWordsIsAnotherReport(t *testing.T) {
	s := newStation(t, "e2e_routines_same_form")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))
	send := func(event, what string) string {
		return s.post(s.cashier, "/rounds/report", url.Values{"event": {event}, "what": {what}, "token": {strings.Repeat("k", 32)}}).Header().Get("Location")
	}
	floor := send("hazard", "wet floor")
	s.tick()
	s.mail.sent = nil
	knife := send("hazard", "man with a knife outside") // in the same instant, too
	if knife == floor || strings.Contains(knife, "joined") || !strings.Contains(s.get(s.cashier, knife), "man with a knife outside") {
		t.Fatalf("the second report led to %s, the first to %s", knife, floor)
	}
	s.tick()
	if len(s.mail.sent) != 2 || !strings.Contains(s.mail.sent[0].Body, knife+"\n") {
		t.Fatalf("%d emails about the knife, want one for each manager", len(s.mail.sent))
	}
	// A double tap on the changed form, and the first form sent once more.
	s.now = s.now.Add(30 * time.Second)
	if again := send("hazard", "man with a knife outside"); again != knife+"?joined=1" {
		t.Errorf("a double tap led to %s", again)
	}
	if again := send("hazard", "wet floor"); again != floor+"?joined=1" {
		t.Errorf("the first form again led to %s", again)
	}
	s.tick()
	if n := s.count(`SELECT count(*) FROM routine_rounds`); n != 2 || len(s.mail.sent) != 2 {
		t.Errorf("%d reports and %d emails, want 2 and 2", n, len(s.mail.sent))
	}
	page := s.get(s.cashier, knife+"?joined=1")
	if !regexp.MustCompile(`Added to your report from 1:05 PM\. Something else\? <a href="/myday\?new=[0-9a-f]{32}#report">Write what happened</a>\.`).MatchString(page) {
		t.Error("the page does not say that it joined the earlier report")
	}
	if strings.Contains(s.get(s.cashier, knife), "Added to your report") {
		t.Error("a new report is called an old one")
	}

	// Broken equipment: one repair for each thing, however often it is sent.
	pump, cooler := send("equipment_failure", "Pump 4 is dark"), send("equipment_failure", "Cooler is warm")
	if pump == cooler || send("equipment_failure", "Cooler is warm") != cooler+"?joined=1" || send("equipment_failure", "Pump 4 is dark") != pump+"?joined=1" {
		t.Error("breakdowns were mixed up")
	}
	if n := s.count(`SELECT count(*) FROM tasks WHERE title LIKE 'Repair:%'`); n != 2 {
		t.Errorf("%d repairs for two breakdowns", n)
	}

	// Taps at the same moment, on both kinds.
	for i, ev := range []string{"hazard", "equipment_failure"} {
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() { send(ev, "at once") })
		}
		wg.Wait()
		if n := s.count(`SELECT count(*) FROM routine_rounds WHERE report = 'at once'`); n != i+1 {
			t.Errorf("%s: %d reports after six taps at once, want %d", ev, n, i+1)
		}
	}
	if n := s.count(`SELECT count(*) FROM tasks WHERE title = 'Repair: at once'`); n != 1 {
		t.Errorf("%d repairs after six taps at once", n)
	}
}

func TestHourlyEmailWithAnEmergencySaysCall911(t *testing.T) {
	s := newStation(t, "e2e_routines_hourly_911")
	s.open()
	s.only("chicken-cook", "medical")
	starts := func() bool {
		s.t.Helper()
		if len(s.mail.sent) == 0 || !strings.Contains(s.mail.sent[0].Subject, "attention") {
			t.Fatalf("no hourly email: %+v", s.mail.sent)
		}
		return strings.HasPrefix(s.mail.sent[0].Body, "This is not a call for help. If anyone may be in danger, call 911 first, then the store.\n\n")
	}
	s.at("2026-12-23 14:01")
	s.tick()
	s.at("2026-12-23 15:01")
	s.tick()
	if starts() {
		t.Error("a late chicken check is no emergency")
	}
	s.report(s.cashier, "medical", "")
	s.tick()
	s.mail.sent = nil
	s.at("2026-12-23 16:10")
	s.tick()
	if !starts() {
		t.Errorf("the email starts with %q", s.mail.sent[0].Body[:60])
	}
}

// When the mail server never answers, an emergency goes to that person one
// more time. Every other email that may have arrived is left at one.
func TestUnansweredEmergencyIsSentOnceMore(t *testing.T) {
	s := newStation(t, "e2e_routines_unanswered")
	s.open()
	s.only("fire", "medical", "gas-smell")
	p := s.picky()
	owner := map[string]bool{"owner@example.com": true}
	got := func() (out []mail.Message) {
		for _, m := range p.tried {
			if m.To == "owner@example.com" {
				out = append(out, m)
			}
		}
		return out
	}
	hours := func() { // minute by minute, past every retry
		for range 50 {
			s.now = s.now.Add(time.Minute)
			s.exec(`UPDATE routine_rounds SET alerted_at = $1 WHERE report <> ''`, s.now) // not the hourly email
			s.tick()
		}
	}

	// Unanswered twice: two, and no third.
	p.unsure = owner
	s.report(s.owner, "fire", "")
	s.tick()
	s.tick()
	if n := len(got()); n != 1 {
		t.Fatalf("%d emails before the pause, want 1", n)
	}
	s.now = s.now.Add(time.Minute)
	s.tick()
	if n := len(got()); n != 2 {
		t.Fatalf("%d emails after the pause, want 2", n)
	}
	hours()
	list := got()
	if len(list) != 2 {
		t.Fatalf("%d emails the server never answered for, want 2", len(list))
	}
	const first = "This is not a call for help. If anyone may be in danger, call 911 first, then the store.\n\n"
	const same = "You may already have this. It is the same report, not a second one.\n\n"
	a, b := list[0], list[1]
	if a.Subject != b.Subject || strings.Contains(a.Body, same) || b.Body != first+same+strings.TrimPrefix(a.Body, first) {
		t.Errorf("the second copy: %q\n%s", b.Subject, b.Body)
	}
	if n := p.tries["admin@example.com"]; n != 1 {
		t.Errorf("%d emails to the manager whose copy was confirmed, want 1", n)
	}

	// Confirmed: one. The second copy confirmed: two in all.
	p.unsure, p.tried = nil, nil
	s.report(s.owner, "medical", "")
	s.tick()
	hours()
	if n := len(got()); n != 1 {
		t.Errorf("%d emails after a confirmed one, want 1", n)
	}

	// Refused, then unanswered, then refused, then unanswered again: a
	// refusal is tried again as ever, an open answer only once.
	p.tried = nil
	step := func(refuse, unsure bool) {
		p.fail, p.unsure = map[string]bool{"owner@example.com": refuse}, map[string]bool{"owner@example.com": unsure}
		n := len(got())
		if n == 0 {
			s.report(s.owner, "gas_smell", "")
		}
		for range 6 {
			if s.tick(); len(got()) > n {
				return
			}
			s.now = s.now.Add(time.Minute)
		}
		t.Fatalf("no try number %d", n+1)
	}
	step(true, false)
	step(false, true)
	step(true, false)
	step(false, true)
	hours()
	if list := got(); len(list) != 4 || strings.Contains(list[1].Body, same) || !strings.Contains(list[2].Body, same) || strings.Count(list[3].Body, same) != 1 {
		t.Errorf("%d tries, want 4", len(list))
	}

	// Ordinary email: one.
	p.fail, p.unsure, p.tried = nil, owner, nil
	s.exec(`UPDATE routines SET status = 'active', made_until = $1 WHERE key = 'chicken-cook'`, s.now)
	s.exec(`UPDATE routine_settings SET last_alert_at = NULL`)
	s.exec(`UPDATE routine_rounds SET alerted_at = $1`, s.now)
	s.exec(`INSERT INTO routine_rounds (workspace_id, routine_id, occurs_at, due_at, title, category, department, role, priority, steps, proof, approval, basis)
		SELECT workspace_id, id, $1::timestamptz - interval '7 minutes', $1::timestamptz - interval '1 minute', title, category, department, role, priority, steps, proof, approval, basis FROM routines WHERE key = 'chicken-cook'`, s.now)
	for range 20 {
		s.tick()
		s.now = s.now.Add(time.Minute)
	}
	if list := got(); len(list) != 1 || !strings.Contains(list[0].Subject, "attention") {
		t.Errorf("%d ordinary emails the server never answered for, want 1", len(list))
	}
	// Nor is yesterday's summary.
	p.tried = nil
	s.at("2026-12-24 07:00")
	for range 40 {
		s.tick()
		s.now = s.now.Add(time.Minute)
	}
	n := 0
	for _, m := range got() {
		if strings.Contains(m.Subject, "rounds done on") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d summaries the server never answered for, want 1", n)
	}
}

// "Something else? Write what happened" is always another report.
func TestSomethingElseIsANewReport(t *testing.T) {
	s := newStation(t, "e2e_routines_something_else")
	s.open()
	s.exec(`INSERT INTO time_entries (staff_id, clock_in) VALUES ($1, $2)`, s.cashierID, s.now.Add(-time.Hour))
	first := s.report(s.cashier, "incident", "")
	s.tick()
	s.now = s.now.Add(2 * time.Minute)
	again := s.report(s.cashier, "incident", "")
	if again != first+"?joined=1" {
		t.Fatalf("the second tap led to %s", again)
	}
	link := regexp.MustCompile(`href="(/myday\?new=[0-9a-f]{32})#report"`).FindStringSubmatch(s.get(s.cashier, again))
	if link == nil {
		t.Fatal("no way to report something else")
	}
	// The form as the page shows it: opened, reloaded or reached with Back.
	form := func(path string) url.Values {
		t.Helper()
		page := s.get(s.cashier, path)
		m := regexp.MustCompile(`(?s)<details class="rd-more" id="report"[^>]*>.*?</details>`).FindString(page)
		out := url.Values{}
		for _, f := range regexp.MustCompile(`type="hidden" name="(\w+)" value="([^"]*)"`).FindAllStringSubmatch(m, -1) {
			out.Set(f[1], f[2])
		}
		return out
	}
	send := func(f url.Values, event, what string) string {
		f.Set("event", event)
		f.Set("what", what)
		return s.post(s.cashier, "/rounds/report", f).Header().Get("Location")
	}
	if !strings.Contains(s.get(s.cashier, link[1]), `id="report" open`) || form("/myday").Get("new") != "" {
		t.Error("the form is closed after the link, or every form is marked new")
	}

	s.tick()
	s.mail.sent = nil
	const gun = "a second man, with a gun"
	second := send(form(link[1]), "incident", gun)
	if second == first || strings.Contains(second, "joined") || strings.Contains(s.get(s.cashier, first), gun) || !strings.Contains(s.get(s.cashier, second), gun) {
		t.Fatalf("the second man led to %s, the first report is %s", second, first)
	}
	s.tick()
	if len(s.mail.sent) != 2 || !strings.Contains(s.mail.sent[0].Body, second+"\n") {
		t.Fatalf("%d emails about the second man, want one for each manager", len(s.mail.sent))
	}

	// A double tap, or Back, which fetches the page again: the same report.
	s.now = s.now.Add(20 * time.Second)
	if x := send(form(link[1]), "incident", gun); x != second+"?joined=1" {
		t.Errorf("a double tap led to %s", x)
	}
	s.tick()
	if n := s.count(`SELECT count(*) FROM routine_rounds`); n != 2 || len(s.mail.sent) != 2 {
		t.Errorf("%d reports and %d emails after a double tap, want 2 and 2", n, len(s.mail.sent))
	}
	// Back and other words, or an earlier report's own words: another one.
	third := send(form(link[1]), "incident", "they took the till")
	fourth := send(form(link[1]), "incident", "")
	if third == second || strings.Contains(third, "joined") || fourth == first || strings.Contains(fourth, "joined") {
		t.Errorf("after Back: %s and %s joined an earlier report", third, fourth)
	}
	// Many taps at once on a new form.
	other := regexp.MustCompile(`href="(/myday\?new=[0-9a-f]{32})#report"`).FindStringSubmatch(s.get(s.cashier, first+"?joined=1"))
	f, before := form(other[1]), s.count(`SELECT count(*) FROM routine_rounds`)
	var wg sync.WaitGroup
	for range 6 {
		g := url.Values{"token": f["token"], "new": f["new"]}
		wg.Go(func() { send(g, "incident", "at once") })
	}
	wg.Wait()
	if n := s.count(`SELECT count(*) FROM routine_rounds`); n != before+1 {
		t.Errorf("six taps at once made %d reports", n-before)
	}

	// The mark opens nothing else.
	marked := func(who domain.Account, event, what, token string) string {
		return s.post(who, "/rounds/report", url.Values{"event": {event}, "what": {what}, "token": {token}, "new": {"1"}}).Header().Get("Location")
	}
	tok := strings.Repeat("e", 32)
	before = s.count(`SELECT count(*) FROM routine_rounds`)
	for name, loc := range map[string]string{
		"no words":         marked(s.cashier, "customer_complaint", "", tok),
		"too many words":   marked(s.cashier, "incident", strings.Repeat("x", 1001), tok),
		"no such event":    marked(s.cashier, "party", "x", tok),
		"no token":         marked(s.cashier, "incident", "x", ""),
		"another business": marked(s.stranger, "incident", "x", f.Get("token")),
	} {
		if !strings.HasPrefix(loc, "/myday?err=") {
			t.Errorf("%s: %s", name, loc)
		}
	}
	if n := s.count(`SELECT count(*) FROM routine_rounds`); n != before {
		t.Errorf("the mark let %d reports through", n-before)
	}
	if form("/myday?new=%22%3E%3Cb%3E").Get("new") != "" {
		t.Error("a made-up token was taken into the page")
	}
}
