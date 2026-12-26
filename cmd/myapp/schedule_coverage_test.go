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

// TestScheduleCoverage covers the checks before a week is published (#429):
// overlaps (including an overnight shift from the previous Sunday) and
// shifts for people who have left must be fixed; empty days must be
// acknowledged; the publication is recorded and confirmed; editing a
// published shift needs a new publish; days follow the workspace's time
// zone; and staff never see the warnings.
func TestScheduleCoverage(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_schedule_coverage")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "cov-owner@example.test")
	ws := owner.Workspace.ID
	// Sunday 10pm in Chicago is Monday 4am UTC: days must follow Chicago.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = 'America/Chicago' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	staff := func(first, status string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
			VALUES ($1, $2, 'Cov', 'Clerk', $3, $4, 20, 'hourly') RETURNING id`, ws, first, strings.ToLower(first)+"@cov.test", status).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ana, ben, cy := staff("Ana", "active"), staff("Ben", "active"), staff("Cy", "active")
	member, err := accounts.UpsertUser(ctx, "ana@cov.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	logins := 0
	login := func(userID int) string {
		t.Helper()
		logins++
		token := strings.Repeat("c", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": login(owner.User.ID)}}
	staffB := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": login(member.ID)}}

	add := func(staffID int, date, start, end string) {
		t.Helper()
		office.expect(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(staffID)}, "date": {date},
			"start": {start}, "end": {end}}, "/schedule", "msg", "added")
	}
	shiftID := func(staffID int, local string) string {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE staff_id = $1
			AND to_char(starts_at AT TIME ZONE 'America/Chicago', 'YYYY-MM-DD HH24:MI') = $2`, staffID, local).Scan(&id); err != nil {
			t.Fatalf("shift %d at %s: %v", staffID, local, err)
		}
		return strconv.Itoa(id)
	}
	published := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM shifts WHERE workspace_id = $1 AND published_at IS NOT NULL
			AND starts_at >= '2030-01-14 00:00 America/Chicago'`, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	const week = "2030-01-14" // Monday
	// The week before: Ana's overnight Sunday shift into Monday morning.
	add(ana, "2030-01-13", "22:00", "06:00")
	// This week: every day covered; Sunday only by a late evening shift.
	for _, d := range []string{"14", "15", "16", "17", "18", "19"} {
		add(ben, "2030-01-"+d, "09:00", "17:00")
	}
	// Ana takes it, so Ben stays at 40 hours: past that the owner is also
	// asked about overtime, which has its own test (#1738).
	add(ana, "2030-01-20", "22:00", "23:30")
	add(ana, "2030-01-14", "05:00", "13:00") // overlaps her overnight shift
	add(cy, "2030-01-16", "12:00", "16:00")
	if _, err := pool.Exec(ctx, `UPDATE staff SET status = 'inactive' WHERE id = $1`, cy); err != nil {
		t.Fatal(err)
	}

	page := office.page("/schedule?week=" + week)
	for _, want := range []string{"Before you publish", "Must fix:", "Ana Cov is booked twice: Sun 10pm–6am and Mon 5am–1pm",
		"Cy Cov is no longer active", "Fix 2 problems"} {
		if !strings.Contains(page, want) {
			t.Errorf("manager page should show %q", want)
		}
	}
	if strings.Contains(page, "Nobody is scheduled") {
		t.Error("every day is covered in Chicago time; Sunday 10pm must not count as Monday")
	}
	if body := staffB.page("/schedule?week=" + week); strings.Contains(body, "Before you publish") || strings.Contains(body, "booked twice") {
		t.Error("staff must not see coverage warnings")
	}

	// Blocking problems stop publishing, even with every box ticked.
	office.expect(http.MethodPost, "/schedule/publish", url.Values{"week": {week}, "ack": {"overlap:1-2", "inactive:" + strconv.Itoa(cy)}}, "/schedule", "err", "blocked")
	if n := published(); n != 0 {
		t.Fatalf("%d shifts published despite problems", n)
	}

	// Fix them: move Ana's Monday shift and delete Cy's. Wednesday keeps Ben.
	office.expect(http.MethodPost, "/schedule/shifts/"+shiftID(ana, "2030-01-14 05:00")+"/edit",
		url.Values{"staff": {strconv.Itoa(ana)}, "date": {"2030-01-14"}, "start": {"07:00"}, "end": {"13:00"}, "week": {week}}, "/schedule", "msg", "updated")
	office.expect(http.MethodPost, "/schedule/shifts/"+shiftID(cy, "2030-01-16 12:00")+"/delete", url.Values{"week": {week}}, "/schedule", "msg", "deleted")
	// Saturday's shift is removed: an empty day to acknowledge.
	office.expect(http.MethodPost, "/schedule/shifts/"+shiftID(ben, "2030-01-19 09:00")+"/delete", url.Values{"week": {week}}, "/schedule", "msg", "deleted")

	page = office.page("/schedule?week=" + week)
	if strings.Contains(page, "Must fix:") || !strings.Contains(page, "Nobody is scheduled on Saturday, Jan 19") || !strings.Contains(page, "Publish anyway") {
		t.Fatal("only the empty Saturday should remain, to acknowledge")
	}
	office.expect(http.MethodPost, "/schedule/publish", url.Values{"week": {week}}, "/schedule", "err", "unacknowledged")
	ack := url.Values{"week": {week}, "ack": {"empty-day:2030-01-19"}}
	office.expect(http.MethodPost, "/schedule/publish", ack, "/schedule", "msg", "published")
	if n := published(); n != 7 {
		t.Fatalf("%d shifts published, want 7", n)
	}
	var shifts, records int
	var actor string
	var acknowledged []string
	if err := pool.QueryRow(ctx, `SELECT shift_count, actor_email, acknowledged, (SELECT count(*) FROM schedule_publications WHERE workspace_id = $1)
		FROM schedule_publications WHERE workspace_id = $1 AND week_start = '2030-01-14' ORDER BY id DESC LIMIT 1`, ws).
		Scan(&shifts, &actor, &acknowledged, &records); err != nil {
		t.Fatal(err)
	}
	if shifts != 7 || actor != "cov-owner@example.test" || len(acknowledged) != 1 || !strings.Contains(acknowledged[0], "Saturday, Jan 19") || records != 1 {
		t.Fatalf("publication: %d shifts by %s, acknowledged %v, %d records", shifts, actor, acknowledged, records)
	}
	page = office.page("/schedule?week=" + week)
	if !strings.Contains(page, "by cov-owner@example.test: 7 shifts.") || !strings.Contains(page, "Published as is: Nobody is scheduled on Saturday") {
		t.Error("the page should confirm what was published and what was acknowledged")
	}
	if strings.Contains(staffB.page("/schedule?week="+week), "by cov-owner@example.test:") {
		t.Error("staff must not see the publication record")
	}

	// A repeated publish records nothing new.
	office.expect(http.MethodPost, "/schedule/publish", ack, "/schedule", "msg", "nothing")

	// Editing a published shift hides the change until it's republished.
	office.expect(http.MethodPost, "/schedule/shifts/"+shiftID(ben, "2030-01-15 09:00")+"/edit",
		url.Values{"staff": {strconv.Itoa(ben)}, "date": {"2030-01-15"}, "start": {"10:00"}, "end": {"18:00"}, "week": {week}}, "/schedule", "msg", "updated")
	if body := staffB.page("/schedule?week=" + week); strings.Contains(body, "10am – 6pm") {
		t.Error("staff should not see the edit before it is republished")
	}
	if !strings.Contains(office.page("/schedule?week="+week), "1 not published") {
		t.Error("the edited shift should be a draft again")
	}
	office.expect(http.MethodPost, "/schedule/publish", ack, "/schedule", "msg", "published")
	if body := staffB.page("/schedule?week=" + week); !strings.Contains(body, "10am – 6pm") {
		t.Error("staff should see the republished shift")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schedule_publications WHERE workspace_id = $1`, ws).Scan(&records); err != nil || records != 2 {
		t.Errorf("%d publication records, want 2 (%v)", records, err)
	}
}
