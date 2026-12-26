package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A note or position added to a published shift leaves it on the employee's
// My Day. Giving it to someone else or moving it hides it until the week is
// published again, and a draft stays a draft (#1692).
func TestNoteKeepsShiftPublished(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_schedule_note")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "note-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "note-neighbor@example.test")
	ws := owner.Workspace.ID
	staff := func(ws int, first string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, payment_frequency)
			VALUES ($1, $2, 'Lee', 'Clerk', $3, 'active', 'hourly') RETURNING id`, ws, first, strings.ToLower(first)+"@note.test").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sam, alex := staff(ws, "Sam"), staff(ws, "Alex")
	nora := staff(neighbor.Workspace.ID, "Nora")
	member, err := accounts.UpsertUser(ctx, "sam@note.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	logins := 0
	signIn := func(u domain.User) *browser {
		t.Helper()
		logins++
		token := strings.Repeat("n", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, samB, other := signIn(owner.User), signIn(member), signIn(neighbor.User)

	// Sam works all of today, and a shift that has ended isn't on My Day. So
	// the businesses are where it is about noon now: far from midnight at any
	// hour the test runs, and with no clock change (#1759).
	zone := noonZone(time.Now())
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = $1`, zone.String()); err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(zone).Format(time.DateOnly)
	form := func(staffID int, start, note string) url.Values {
		return url.Values{"staff": {strconv.Itoa(staffID)}, "date": {today}, "start": {start}, "end": {"23:59"},
			"position": {"Cashier"}, "notes": {note}}
	}
	office.expect(http.MethodPost, "/schedule/shifts", form(sam, "00:00", ""), "/schedule", "msg", "added")
	var id int
	if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE workspace_id = $1`, ws).Scan(&id); err != nil {
		t.Fatal(err)
	}
	edit := "/schedule/shifts/" + strconv.Itoa(id) + "/edit"
	published := func() bool {
		t.Helper()
		var p bool
		if err := pool.QueryRow(ctx, `SELECT published_at IS NOT NULL FROM shifts WHERE id = $1`, id).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	publish := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE shifts SET published_at = NOW() WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	office.expect(http.MethodPost, edit, form(sam, "00:00", "Draft note"), "/schedule", "msg", "updated")
	if published() {
		t.Fatal("a note must not publish a draft")
	}

	publish()
	office.expect(http.MethodPost, edit, form(sam, "00:00", "Bring the spare key"), "/schedule", "msg", "saved")
	if body := samB.page("/myday"); strings.Contains(body, "No shift scheduled today") || !strings.Contains(body, "Bring the spare key") {
		t.Fatal("a note on a published shift should show on My Day, and the shift should stay there")
	}
	if body := office.page("/schedule?msg=saved"); !strings.Contains(body, "Your team can see it now") || strings.Contains(body, "1 not published") {
		t.Fatal("the schedule should say the team sees the change, with nothing left to publish")
	}

	// Another business can't touch it.
	other.expect(http.MethodPost, edit, form(nora, "00:00", "Not theirs"), "/schedule", "err", "missing")
	if !published() || strings.Contains(samB.page("/myday"), "Not theirs") {
		t.Fatal("another business changed this shift")
	}

	// New times, then a new person: a draft again, both times.
	office.expect(http.MethodPost, edit, form(sam, "00:30", "Bring the spare key"), "/schedule", "msg", "updated")
	if published() || !strings.Contains(samB.page("/myday"), "No shift scheduled today") {
		t.Fatal("a shift moved to other times should wait to be published again")
	}
	publish()
	office.expect(http.MethodPost, edit, form(alex, "00:30", "Bring the spare key"), "/schedule", "msg", "updated")
	if published() {
		t.Fatal("a shift given to someone else should wait to be published again")
	}
}

// noonZone is a fixed-offset time zone where it is between 12 and 1 PM at t.
func noonZone(t time.Time) *time.Location {
	name := "Etc/GMT"
	// The sign is the other way round: Etc/GMT+5 is five hours behind UTC.
	if behind := t.UTC().Hour() - 12; behind != 0 {
		name += fmt.Sprintf("%+d", behind)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func TestNoonZone(t *testing.T) {
	for h := range 24 {
		at := time.Date(2026, 11, 1, h, 59, 59, 0, time.UTC)
		if got := at.In(noonZone(at)).Hour(); got != 12 {
			t.Errorf("%02d:59 UTC is hour %d in %s", h, got, noonZone(at))
		}
	}
}
