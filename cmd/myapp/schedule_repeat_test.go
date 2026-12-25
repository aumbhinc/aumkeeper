package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TestScheduleRepeat covers repeating a day or one shift on other days
// (#1738). The first part is the founder's acceptance case: four Monday
// shifts totalling 33 hours, repeated Tuesday to Sunday in one step, give
// 24 more draft shifts and 198 more hours, with overtime shown before
// publishing and nothing published by itself. Then: repeating twice adds
// nothing, also when several repeats run together; undo removes only
// untouched drafts; nothing existing is replaced; people who left are not
// scheduled; staff and other businesses can do none of it.
func TestScheduleRepeat(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_schedule_repeat")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "repeat-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "repeat-neighbor@example.test")
	ws := owner.Workspace.ID
	// A 24-hour store in Chicago: an overnight shift crosses midnight there,
	// not in UTC.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = 'America/Chicago' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	// No pay is entered for anyone: a schedule doesn't need it.
	staff := func(workspace int, first string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
			VALUES ($1, $2, 'Lake', '', '', 'active') RETURNING id`, workspace, first).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ana, ben, cy, dee := staff(ws, "Ana"), staff(ws, "Ben"), staff(ws, "Cy"), staff(ws, "Dee")
	staff(neighbor.Workspace.ID, "Nora")
	member, err := accounts.UpsertUser(ctx, "ana@lake.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	logins := 0
	login := func(u domain.User) string {
		t.Helper()
		logins++
		token := strings.Repeat("r", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	newBrowser := func(session string) *browser {
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": session}}
	}
	office, team, other := newBrowser(login(owner.User)), newBrowser(login(member)), newBrowser(login(neighbor.User))
	count := func(where string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM shifts WHERE `+where, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	hours := func(where string, args ...any) float64 {
		t.Helper()
		var h float64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(extract(epoch FROM ends_at - starts_at)), 0) / 3600 FROM shifts WHERE `+where, args...).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	location := func(rec interface{ Header() http.Header }) *url.URL {
		t.Helper()
		u, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return u
	}

	// Monday: four shifts, 33 hours, one of them overnight.
	const week, monday = "2030-01-07", "2030-01-07"
	for _, sh := range []struct {
		who                  int
		start, end, position string
	}{{ana, "06:00", "14:00", "Cashier"}, {ben, "14:00", "22:00", "Cashier"}, {cy, "22:00", "06:00", "Overnight"}, {dee, "10:00", "19:00", "Kitchen"}} {
		office.expect(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(sh.who)}, "date": {monday},
			"start": {sh.start}, "end": {sh.end}, "position": {sh.position}}, "/schedule", "msg", "added")
	}
	if n, h := count("workspace_id = $1", ws), hours("workspace_id = $1", ws); n != 4 || h != 33 {
		t.Fatalf("Monday should have 4 shifts and 33 hours, got %d and %v", n, h)
	}

	// Every day with shifts offers Repeat; the form says what each day gets.
	page := office.page("/schedule?week=" + week)
	if !strings.Contains(page, `href="/schedule?week=2030-01-07&repeat=2030-01-07"`) || strings.Contains(page, "repeat=2030-01-08") {
		t.Fatal("Repeat should be offered on the day that has shifts, and only there")
	}
	form := office.page("/schedule?week=" + week + "&repeat=" + monday)
	for _, want := range []string{"Repeat Monday, Jan 7", "4 shifts, 33 hours", "Whole week", "Weekdays", "Weekend",
		`value="2030-01-08" data-adds="4" data-hours="33.00"`, `value="2030-01-13" data-adds="4" data-hours="33.00" data-prev="2030-01-12" data-after-adds="4" data-after-hours="33.00" data-weekend`, "Empty now", "10pm – 6am"} {
		if !strings.Contains(form, want) {
			t.Fatalf("the repeat form should show %q", want)
		}
	}
	if strings.Contains(form, `name="to" value="2030-01-07"`) {
		t.Fatal("the day being repeated is not one of the days to repeat on")
	}

	// One step: Tuesday to Sunday.
	rest := url.Values{"week": {week}, "day": {monday}, "to": {"2030-01-08", "2030-01-09", "2030-01-10", "2030-01-11", "2030-01-12", "2030-01-13", ""}}
	began := time.Now()
	rec := office.do(http.MethodPost, "/schedule/repeat", rest)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("repeating a day took %v", took)
	}
	done := location(rec)
	if rec.Code != http.StatusSeeOther || done.Path != "/schedule" || !strings.HasSuffix(done.Query().Get("repeated"), "-0") {
		t.Fatalf("repeat: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	batch, _ := strconv.Atoi(strings.TrimSuffix(done.Query().Get("repeated"), "-0"))
	if n, h := count("workspace_id = $1 AND copy_batch = $2 AND published_at IS NULL", ws, batch), hours("workspace_id = $1 AND copy_batch = $2", ws, batch); n != 24 || h != 198 {
		t.Fatalf("the repeat should add 24 draft shifts and 198 hours, got %d and %v", n, h)
	}
	if n := count("workspace_id = $1", ws); n != 28 {
		t.Fatalf("the week should have 28 shifts, got %d", n)
	}
	// Each overnight copy starts at 10pm Chicago time and ends 8 hours later.
	if n := count(`workspace_id = $1 AND staff_id = $2 AND ends_at - starts_at = INTERVAL '8 hours'
		AND (starts_at AT TIME ZONE 'America/Chicago')::time = '22:00' AND position = 'Overnight'`, ws, cy); n != 7 {
		t.Fatalf("the overnight shift should be there 7 times, 10pm to 6am, got %d", n)
	}
	page = office.page(done.RequestURI())
	for _, want := range []string{"Added 24 shifts as drafts on 6 days: 198 hours.", "Your team sees nothing until you publish.",
		`action="/schedule/repeat/` + strconv.Itoa(batch) + `/undo"`, "<b>28</b> shifts", "<b>231</b> hours", "28 not published",
		"Ana Lake is scheduled 56 hours this week, 16 over 40. Overtime pay may apply.",
		"Dee Lake is scheduled 63 hours this week, 23 over 40.", `name="ack" value="overtime:` + strconv.Itoa(cy) + `:3360"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("after the repeat the week should show %q", want)
		}
	}
	if body := team.page(done.RequestURI()); strings.Contains(body, "Cashier") || strings.Contains(body, "Added 24") || strings.Contains(body, "/undo") {
		t.Fatal("a repeat must not publish anything, and its notice and Undo are the owner's")
	}

	// Again, by a second tap or a reload: nothing more.
	office.expect(http.MethodPost, "/schedule/repeat", rest, "/schedule", "repeated", "0-24")
	if !strings.Contains(office.page("/schedule?week="+week+"&repeated=0-24"), "Nothing was added.") {
		t.Fatal("a repeat that adds nothing should say so")
	}
	// Several at once, as from two devices: still each shift once.
	schedule := services.NewScheduleService(repository.NewShiftRepository(repos), repository.NewPayrollRepository(repos))
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	nextWeek := []string{"2030-01-14", "2030-01-15", "2030-01-16"}
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = schedule.Repeat(ctx, services.RepeatInput{WorkspaceID: ws, Day: monday, To: nextWeek}, chicago, owner.User.ID)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := count("workspace_id = $1 AND starts_at >= '2030-01-14 06:00+00'", ws); n != 12 {
		t.Fatalf("six repeats at once onto three days should leave 12 shifts, got %d", n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM shifts WHERE workspace_id = $1 AND starts_at >= '2030-01-14 06:00+00'`, ws); err != nil {
		t.Fatal(err)
	}

	// A list being saved at the same moment holds the same lock: the repeat
	// waits for it, then leaves out the shift the list added.
	saving, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := saving.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('list_import:' || $1::bigint::text, 0))`, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := saving.Exec(ctx, `INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at)
		VALUES ($1, $2, '2030-01-14 07:00 America/Chicago', '2030-01-14 09:00 America/Chicago')`, ws, ana); err != nil {
		t.Fatal(err)
	}
	waited := make(chan services.RepeatResult, 1)
	go func() {
		res, err := schedule.Repeat(ctx, services.RepeatInput{WorkspaceID: ws, Day: monday, To: nextWeek[:1]}, chicago, owner.User.ID)
		if err != nil {
			t.Error(err)
		}
		waited <- res
	}()
	select {
	case res := <-waited:
		saving.Rollback(ctx)
		t.Fatalf("a repeat should wait while a list is being saved, got %+v", res)
	case <-time.After(500 * time.Millisecond):
	}
	if err := saving.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res := <-waited; res.Added != 3 || res.Skipped != 1 {
		t.Fatalf("after the list, the repeat should add 3 and leave Ana out: %+v", res)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM shifts WHERE workspace_id = $1 AND starts_at >= '2030-01-14 06:00+00'`, ws); err != nil {
		t.Fatal(err)
	}

	// One step never books a person twice. Eve works midnight to 8am and
	// again 8pm to 4am. On Tuesday her early copy meets Monday's late shift.
	// On Wednesday and Thursday it would meet the late copy of the day
	// before, added in this same step, so it is left out too.
	eve := staff(ws, "Eve")
	for _, hours := range [][2]string{{"00:00", "08:00"}, {"20:00", "04:00"}} {
		office.expect(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(eve)}, "date": {"2030-02-04"},
			"start": {hours[0]}, "end": {hours[1]}}, "/schedule", "msg", "added")
	}
	form = office.page("/schedule?week=2030-02-04&repeat=2030-02-04")
	for _, want := range []string{`value="2030-02-05" data-adds="1" data-hours="8.00"`, "1 left out, already working then",
		`value="2030-02-06" data-adds="2" data-hours="16.00" data-prev="2030-02-05" data-after-adds="1" data-after-hours="8.00"`} {
		if !strings.Contains(form, want) {
			t.Fatalf("the form for Eve's day should show %q", want)
		}
	}
	office.expect(http.MethodPost, "/schedule/repeat", url.Values{"week": {"2030-02-04"}, "day": {"2030-02-04"}, "to": {"2030-02-05", "2030-02-06", "2030-02-07"}}, "/schedule", "", "")
	var eveShifts, booked int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM shifts WHERE staff_id = $1),
		(SELECT count(*) FROM shifts a JOIN shifts b ON b.staff_id = a.staff_id AND b.id > a.id AND a.starts_at < b.ends_at AND b.starts_at < a.ends_at WHERE a.staff_id = $1)`, eve).Scan(&eveShifts, &booked); err != nil {
		t.Fatal(err)
	}
	if eveShifts != 5 || booked != 0 {
		t.Fatalf("Eve should have her two shifts and three late copies, never two at once: %d shifts, %d booked twice", eveShifts, booked)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM shifts WHERE staff_id = $1`, eve); err != nil {
		t.Fatal(err)
	}

	// Undo takes back what is untouched. A copy the owner has edited stays.
	var edited int
	if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE copy_batch = $1 AND staff_id = $2 ORDER BY starts_at LIMIT 1`, batch, ana).Scan(&edited); err != nil {
		t.Fatal(err)
	}
	office.expect(http.MethodPost, "/schedule/shifts/"+strconv.Itoa(edited)+"/edit", url.Values{"staff": {strconv.Itoa(ana)}, "date": {"2030-01-08"},
		"start": {"07:00"}, "end": {"14:00"}, "position": {"Cashier"}}, "/schedule", "msg", "updated")
	undo := "/schedule/repeat/" + strconv.Itoa(batch) + "/undo"
	other.expect(http.MethodPost, undo, url.Values{"week": {week}}, "/schedule", "undone", "0-0")
	team.expect(http.MethodPost, undo, url.Values{"week": {week}}, "/schedule", "err", "forbidden")
	if n := count("workspace_id = $1", ws); n != 28 {
		t.Fatalf("only the owner's side may undo: %d shifts left", n)
	}
	office.expect(http.MethodPost, undo, url.Values{"week": {week}}, "/schedule", "undone", "23-1")
	if n := count("workspace_id = $1", ws); n != 5 || count("id = $1", edited) != 1 {
		t.Fatalf("undo should leave Monday and the edited copy: %d shifts", n)
	}
	if !strings.Contains(office.page("/schedule?week="+week+"&undone=23-1"), "Undone: 23 shifts removed. 1 shift stayed") {
		t.Fatal("undo should say what it removed and what stayed")
	}
	office.expect(http.MethodPost, undo, url.Values{"week": {week}}, "/schedule", "undone", "0-1")

	// Tuesday now holds Ana 7am to 2pm. Repeating Monday there again leaves
	// her out and changes nothing of hers; the form says so first.
	form = office.page("/schedule?week=" + week + "&repeat=" + monday)
	if !strings.Contains(form, `value="2030-01-08" data-adds="3" data-hours="25.00"`) || !strings.Contains(form, "1 shift already; 1 left out, already working then") {
		t.Fatal("the form should say a day already has someone working then")
	}
	rec = office.do(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "day": {monday}, "to": {"2030-01-08"}})
	if got := location(rec).Query().Get("repeated"); !strings.HasSuffix(got, "-1") {
		t.Fatalf("repeat onto a day with one of the same shifts: got %q", got)
	}
	if n := count(`workspace_id = $1 AND staff_id = $2 AND starts_at >= '2030-01-08 06:00+00' AND starts_at < '2030-01-09 06:00+00'`, ws, ana); n != 1 || count("id = $1 AND (starts_at AT TIME ZONE 'America/Chicago')::time = '07:00'", edited) != 1 {
		t.Fatal("an existing shift must not be replaced or doubled")
	}
	if !strings.Contains(office.page(location(rec).RequestURI()), "1 shift was left out") {
		t.Fatal("the notice should say what was left out")
	}

	// One shift, repeated on days of another week.
	var anaMonday int
	if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE staff_id = $1 ORDER BY starts_at LIMIT 1`, ana).Scan(&anaMonday); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(office.page("/schedule/shifts/"+strconv.Itoa(anaMonday)+"/edit"), "repeat_shift="+strconv.Itoa(anaMonday)) {
		t.Fatal("a shift should offer to be repeated")
	}
	if body := office.page("/schedule?week=" + week + "&repeat_shift=" + strconv.Itoa(anaMonday)); !strings.Contains(body, "Repeat this shift") || !strings.Contains(body, "1 shift, 8 hours") {
		t.Fatal("the form for one shift should show that shift")
	}
	rec = office.do(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "shift": {strconv.Itoa(anaMonday)}, "to": {"2030-01-21", "2030-01-23", "2030-01-21"}})
	if got := location(rec).Query().Get("repeated"); !strings.HasSuffix(got, "-0") || count("workspace_id = $1 AND staff_id = $2 AND starts_at >= '2030-01-21'", ws, ana) != 2 {
		t.Fatalf("one shift on two other days: got %q", got)
	}

	// Choosing no day, or something that isn't a date, goes back to the form.
	office.expect(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "day": {monday}}, "/schedule", "rerr", "days")
	office.expect(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "day": {monday}, "to": {monday}}, "/schedule", "rerr", "days")
	office.expect(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "day": {monday}, "to": {"tomorrow"}}, "/schedule", "rerr", "date")
	if !strings.Contains(office.page("/schedule?week="+week+"&repeat="+monday+"&rerr=days"), "Choose at least one other day.") {
		t.Fatal("the form should say what to fix")
	}
	office.expect(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "day": {"2030-01-12"}, "to": {"2030-01-13"}}, "/schedule", "err", "norepeat")

	// Someone who has left is not scheduled again.
	if _, err := pool.Exec(ctx, `UPDATE staff SET status = 'inactive' WHERE id = $1`, dee); err != nil {
		t.Fatal(err)
	}
	rec = office.do(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "day": {monday}, "to": {"2030-01-10"}})
	if got := location(rec).Query().Get("repeated"); !strings.HasSuffix(got, "-1") || count("workspace_id = $1 AND staff_id = $2 AND starts_at >= '2030-01-10'", ws, dee) != 0 {
		t.Fatalf("someone who left was scheduled: %q", got)
	}

	// Staff can't repeat or open the form; another business reaches nothing.
	before := count("TRUE")
	team.expect(http.MethodPost, "/schedule/repeat", rest, "/schedule", "err", "forbidden")
	if strings.Contains(team.page("/schedule?week="+week+"&repeat="+monday), `id="repeat-form"`) {
		t.Fatal("staff should not get the repeat form")
	}
	other.expect(http.MethodPost, "/schedule/repeat", rest, "/schedule", "err", "norepeat")
	other.expect(http.MethodPost, "/schedule/repeat", url.Values{"week": {week}, "shift": {strconv.Itoa(anaMonday)}, "to": {"2030-01-09"}}, "/schedule", "err", "missing")
	if body := other.page("/schedule?week=" + week + "&repeat_shift=" + strconv.Itoa(anaMonday)); strings.Contains(body, `id="repeat-form"`) || strings.Contains(body, "Ana Lake") {
		t.Fatal("another business saw this shift")
	}
	if body := other.page("/schedule?week=" + week + "&repeated=" + strconv.Itoa(batch) + "-0"); strings.Contains(body, "Added") {
		t.Fatal("another business saw this repeat")
	}
	if after := count("TRUE"); after != before {
		t.Fatalf("staff or another business changed the schedule: %d shifts, then %d", before, after)
	}

	// Publishing still asks about each overtime warning, and nothing less.
	if _, err := pool.Exec(ctx, `UPDATE staff SET status = 'active' WHERE id = $1`, dee); err != nil {
		t.Fatal(err)
	}
	office.expect(http.MethodPost, "/schedule/repeat", rest, "/schedule", "", "")
	office.expect(http.MethodPost, "/schedule/publish", url.Values{"week": {week}}, "/schedule", "err", "unacknowledged")
	// A tick is for the hours the owner saw. One from before more shifts
	// arrived is not accepted for the new total.
	stale := url.Values{"week": {week}}
	for _, id := range []int{ana, ben, cy, dee} {
		stale.Add("ack", "overtime:"+strconv.Itoa(id)+":2460") // 41 hours
	}
	office.expect(http.MethodPost, "/schedule/publish", stale, "/schedule", "err", "unacknowledged")
	ack := url.Values{"week": {week}}
	for _, m := range regexp.MustCompile(`name="ack" value="(overtime:\d+:\d+)"`).FindAllStringSubmatch(office.page("/schedule?week="+week), -1) {
		ack.Add("ack", m[1])
	}
	if len(ack["ack"]) != 4 {
		t.Fatalf("the page should ask about four people's overtime, got %v", ack["ack"])
	}
	office.expect(http.MethodPost, "/schedule/publish", ack, "/schedule", "msg", "published")
	if body := team.page("/schedule?week=" + week); !strings.Contains(body, "10pm – 6am") {
		t.Fatal("the team should see the week once the owner publishes it")
	}
	var acknowledged []string
	if err := pool.QueryRow(ctx, `SELECT acknowledged FROM schedule_publications WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, ws).Scan(&acknowledged); err != nil || len(acknowledged) != 4 {
		t.Fatalf("the publication should record the four overtime warnings: %v (%v)", acknowledged, err)
	}
	// A published copy is not removed by an undo.
	var lastBatch int
	if err := pool.QueryRow(ctx, `SELECT max(copy_batch) FROM shifts WHERE workspace_id = $1 AND starts_at < '2030-01-14'`, ws).Scan(&lastBatch); err != nil {
		t.Fatal(err)
	}
	published := count("workspace_id = $1 AND copy_batch = $2", ws, lastBatch)
	office.expect(http.MethodPost, "/schedule/repeat/"+strconv.Itoa(lastBatch)+"/undo", url.Values{"week": {week}}, "/schedule", "undone", "0-"+strconv.Itoa(published))
	// Its notice, opened again, no longer calls them drafts or offers Undo.
	if body := office.page("/schedule?week=" + week + "&repeated=" + strconv.Itoa(lastBatch) + "-0"); !strings.Contains(body, "They have been published since.") ||
		strings.Contains(body, "as drafts") || strings.Contains(body, "/undo") {
		t.Fatal("after publishing, a repeat's notice should say so and offer no undo")
	}
}
