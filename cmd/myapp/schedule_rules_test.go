package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A business saves when it is open and its rules, and the week is checked
// against them before it is published (#1822).
func TestScheduleOpenHoursAndRules(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_schedule_rules")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner, neighbor := newAccount(t, ctx, pool, "rules-owner@example.test"), newAccount(t, ctx, pool, "rules-neighbor@example.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = 'America/Chicago'`); err != nil {
		t.Fatal(err)
	}
	member, err := accounts.UpsertUser(ctx, "rules-staff@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signedIn := func(userID int, c string) *browser {
		t.Helper()
		token := strings.Repeat(c, 43)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, staffB, other := signedIn(owner.User.ID, "r"), signedIn(member.ID, "s"), signedIn(neighbor.User.ID, "u")
	person := func(name string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, payment_frequency)
			VALUES ($1, $2, 'Lake', '', '', 'active', 'hourly') RETURNING id`, ws, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ana, lax := person("Ana"), person("Lax")
	const week = "2030-01-14"
	for _, d := range []string{"14", "15", "16", "17", "18"} {
		office.expect(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(ana)}, "date": {"2030-01-" + d}, "start": {"06:00"}, "end": {"16:00"}}, "/schedule", "msg", "added")
	}

	page := office.page("/schedule?week=" + week)
	for _, want := range []string{"Set your open hours", "Nobody is scheduled on Saturday, Jan 19", "Try this:", "Lax Lake has 0 hours", "would leave Ana Lake with 40.", "Change this shift"} {
		if !strings.Contains(page, want) {
			t.Errorf("before hours are saved the week should show %q", want)
		}
	}

	form := url.Values{"week": {week}, "rest": {"15"}, "daily": {"8"}, "notice": {""}}
	for i := range 5 {
		n := strconv.Itoa(i)
		form.Set("open"+n, "1")
		form.Set("from"+n, "06:00")
		form.Set("to"+n, "02:00") // the next morning
		form.Set("people"+n, "1")
	}
	// Staff can neither see nor change them; bad numbers save nothing and
	// keep what was typed.
	staffB.expect(http.MethodPost, "/schedule/rules", form, "/schedule", "err", "forbidden")
	staffB.expect(http.MethodGet, "/schedule/rules", nil, "/schedule", "err", "forbidden")
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad.Set("people2", "0")
	if rec := office.do(http.MethodPost, "/schedule/rules", bad); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Not saved.") || !strings.Contains(rec.Body.String(), `name="to0" value="02:00"`) {
		t.Fatalf("bad rules: %d", rec.Code)
	}
	var saved int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schedule_rules`).Scan(&saved); err != nil || saved != 0 {
		t.Fatalf("%d rows saved, %v", saved, err)
	}
	office.expect(http.MethodPost, "/schedule/rules", form, "/schedule", "msg", "rules")
	if got := office.page("/schedule/rules"); !strings.Contains(got, `name="to4" value="02:00"`) || !strings.Contains(got, `name="rest" min="0" max="24" inputmode="numeric" value="15"`) || strings.Count(got, ` value="1" checked>`) != 5 {
		t.Error("the form should show what was saved, with the weekend closed")
	}

	page = office.page("/schedule?week=" + week)
	for _, want := range []string{"Monday, Jan 14: nobody is scheduled 4pm–Tue 2am.", "14 hours off between Mon 6am–4pm and Tue 6am–4pm", "over your 8-hour day"} {
		if !strings.Contains(page, want) {
			t.Errorf("the checked week should show %q", want)
		}
	}
	if strings.Contains(page, "Saturday, Jan 19:") || strings.Contains(page, "Nobody is scheduled on") || strings.Contains(page, "Set your open hours") {
		t.Error("a closed day is not a gap, and the hours are already set")
	}
	if strings.Contains(staffB.page("/schedule?week="+week), "nobody is scheduled") {
		t.Error("staff should not see the checks")
	}
	if got := other.page("/schedule/rules"); strings.Contains(got, "02:00") {
		t.Error("another business sees these hours")
	}

	// The owner can publish anyway, and what was accepted is recorded.
	office.expect(http.MethodPost, "/schedule/publish", url.Values{"week": {week}}, "/schedule", "err", "unacknowledged")
	ack := url.Values{"week": {week}}
	for _, part := range strings.Split(page, `name="ack" value="`)[1:] {
		ack.Add("ack", part[:strings.Index(part, `"`)])
	}
	office.expect(http.MethodPost, "/schedule/publish", ack, "/schedule", "msg", "published")
	if !strings.Contains(office.page("/schedule?week="+week), "Published as is:") {
		t.Error("the accepted gaps should be on record")
	}

	// Across Sunday midnight, as the week is read from the database: Monday
	// morning's shift covers Sunday's late hours, and rules out its person.
	add := func(staff int, date, start, end string) {
		t.Helper()
		office.expect(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(staff)}, "date": {date}, "start": {start}, "end": {end}}, "/schedule", "msg", "added")
	}
	office.expect(http.MethodPost, "/schedule/rules", url.Values{"open6": {"1"}, "from6": {"20:00"}, "to6": {"04:00"}, "people6": {"1"}}, "/schedule", "msg", "rules")
	add(ana, "2030-02-10", "20:00", "00:00")
	if !strings.Contains(office.page("/schedule?week=2030-02-04"), "nobody is scheduled midnight–4am") {
		t.Error("Sunday's hours after midnight are uncovered")
	}
	add(lax, "2030-02-11", "00:00", "04:00")
	if strings.Contains(office.page("/schedule?week=2030-02-04"), "nobody is scheduled") {
		t.Error("Monday's early shift covers Sunday night")
	}
	for _, d := range []string{"01-28", "01-29", "01-30", "01-31", "02-01"} {
		add(ana, "2030-"+d, "09:00", "17:00")
		add(lax, "2030-"+d, "09:00", "13:00")
	}
	add(ana, "2030-02-03", "20:00", "04:00")
	if !strings.Contains(office.page("/schedule?week=2030-01-28"), "isn&#39;t scheduled Sun 8pm–4am") {
		t.Error("Lax is free on Sunday night")
	}
	add(lax, "2030-02-04", "00:00", "08:00")
	if strings.Contains(office.page("/schedule?week=2030-01-28"), "Try this:") {
		t.Error("Lax works Monday from midnight and can't take Sunday night")
	}

	// Ana's own Monday: too soon after one Sunday night, during the other.
	office.expect(http.MethodPost, "/schedule/rules", url.Values{"rest": {"8"}}, "/schedule", "msg", "rules")
	add(ana, "2030-02-11", "06:00", "14:00")
	if !strings.Contains(office.page("/schedule?week=2030-02-04"), "Ana Lake has only 6 hours off between Sun 8pm") {
		t.Error("Sunday's shift should be checked against Monday's rest")
	}
	add(ana, "2030-02-04", "03:00", "05:00")
	if !strings.Contains(office.page("/schedule?week=2030-01-28"), "Ana Lake is booked twice: Sun 8pm–4am and Mon 3am–5am") {
		t.Error("Sunday's shift runs into Monday's")
	}
	office.expect(http.MethodPost, "/schedule/publish", url.Values{"week": {"2030-01-28"}}, "/schedule", "err", "blocked")
}
