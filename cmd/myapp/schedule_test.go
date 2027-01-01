package main

import (
	"context"
	"crypto/sha256"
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

// TestStaffSchedule covers planning shifts: owners add, edit, copy and
// publish a week; staff see only published shifts and their own next
// shifts on My Day; nothing crosses to another business.
func TestStaffSchedule(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_schedule")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "sched-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "sched-neighbor@example.test")
	staff := func(ws int, first, freq string, wage float64) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
			VALUES ($1, $2, 'Lee', 'Clerk', $3, 'active', $4, $5) RETURNING id`, ws, first, strings.ToLower(first)+"@sched.test", wage, freq).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sam := staff(owner.Workspace.ID, "Sam", "hourly", 20)
	alex := staff(owner.Workspace.ID, "Alex", "monthly", 4000)
	outsider := staff(neighbor.Workspace.ID, "Nora", "hourly", 18)
	member, err := accounts.UpsertUser(ctx, "sam@sched.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	logins := 0
	login := func(u domain.User) string {
		t.Helper()
		logins++
		token := strings.Repeat("s", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	newBrowser := func(session string) *browser {
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": session}}
	}
	office, samB, other := newBrowser(login(owner.User)), newBrowser(login(member)), newBrowser(login(neighbor.User))

	const week = "2030-01-07" // a Monday
	if body := office.page("/schedule?week=" + week); !strings.Contains(body, "Sam Lee") || !strings.Contains(body, "Alex Lee") || !strings.Contains(body, "Jan 7 – 13, 2030") {
		t.Fatal("the schedule should list the team for the week")
	}

	add := func(staffID int, date, start, end, position string) {
		t.Helper()
		office.expect(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(staffID)}, "date": {date},
			"start": {start}, "end": {end}, "position": {position}}, "/schedule", "msg", "added")
	}
	add(sam, "2030-01-07", "09:00", "17:00", "Cashier")
	add(alex, "2030-01-08", "22:00", "06:00", "Overnight stock")
	var startsAt, endsAt time.Time
	if err := pool.QueryRow(ctx, `SELECT starts_at, ends_at FROM shifts WHERE staff_id = $1`, alex).Scan(&startsAt, &endsAt); err != nil || endsAt.Sub(startsAt) != 8*time.Hour {
		t.Fatalf("an overnight shift should end the next morning: %v → %v (%v)", startsAt, endsAt, err)
	}

	bad := []url.Values{
		{"date": {"2030-01-07"}, "start": {"09:00"}, "end": {"17:00"}},
		{"staff": {strconv.Itoa(sam)}, "date": {"2030-01-07"}, "start": {"9am"}, "end": {"17:00"}},
		{"staff": {strconv.Itoa(outsider)}, "date": {"2030-01-07"}, "start": {"09:00"}, "end": {"17:00"}},
		{"staff": {strconv.Itoa(sam)}, "date": {"someday"}, "start": {"09:00"}, "end": {"17:00"}},
	}
	for i, form := range bad {
		if rec := office.do(http.MethodPost, "/schedule/shifts", form); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("bad shift %d: got %d", i, rec.Code)
		}
	}

	page := office.page("/schedule?week=2030-01-09")
	for _, want := range []string{"9am – 5pm", "Cashier", "10pm – 6am", "2 not published", "$160", "Publish 2 shifts", "16</b> hours"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the week should show %q", want)
		}
	}

	if !strings.Contains(page, "Copy from day") || !strings.Contains(page, "</svg>Download</summary>") || !strings.Contains(page, "format=pdf") || !strings.Contains(page, "format=csv") {
		t.Fatal("missing schedule actions")
	}
	preview := office.page("/schedule?week=2030-01-14&repeat=2030-01-07")
	if !strings.Contains(preview, "repeat-sheet") || !strings.Contains(preview, "9am") {
		t.Fatal("could not preview a source day from a different week")
	}
	// The printed week carries the business and AumKeeper. The contact line
	// appears once the business has saved one, and never on another's.
	if !strings.Contains(page, `class="lh-name">`+owner.Workspace.Name+`<`) || !strings.Contains(page, `class="sc-madeby"`) || strings.Contains(page, "1400 Lake Rd") {
		t.Fatal("print letterhead without a saved address")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO storefronts (workspace_id, slug, display_name, pickup_address, public_phone) VALUES ($1, 'sched-shop', 'Shop', $2, '555-0100')`, owner.Workspace.ID, "1400 Lake Rd,\r\nBossier City, LA"); err != nil {
		t.Fatal(err)
	}
	for _, viewer := range []*browser{office, samB} {
		if !strings.Contains(viewer.page("/schedule?week="+week), "<p>1400 Lake Rd · Bossier City, LA · 555-0100</p>") {
			t.Fatal("print letterhead should show the saved address and phone")
		}
	}
	if strings.Contains(other.page("/schedule?week="+week), "1400 Lake Rd") {
		t.Fatal("another business printed this address")
	}
	for _, viewer := range []*browser{office, samB} {
		rec := viewer.do(http.MethodGet, "/schedule?week=2030-01-09&format=pdf", nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/pdf" ||
			!strings.Contains(rec.Header().Get("Content-Disposition"), "schedule-2030-01-07.pdf") ||
			!strings.HasPrefix(rec.Body.String(), "%PDF-") {
			t.Fatalf("schedule PDF response: %d %v", rec.Code, rec.Header())
		}
	}

	sheet := func(b *browser) string {
		rec := b.do(http.MethodGet, "/schedule?week=2030-01-09&format=csv", nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.Contains(rec.Header().Get("Content-Disposition"), "schedule-2030-01-07.csv") {
			t.Fatalf("schedule CSV response: %d %v", rec.Code, rec.Header())
		}
		return rec.Body.String()
	}
	if got := sheet(office); !strings.Contains(got, "Team,Mon Jan 7 2030,Tue Jan 8 2030") || !strings.Contains(got, "Sam Lee,DRAFT 9am - 5pm (Cashier),") || strings.Contains(got, "160") {
		t.Fatalf("the manager's sheet should show drafts and no pay: %s", got)
	}
	if got := sheet(samB); !strings.Contains(got, "Sam Lee") || strings.Contains(got, "9am") {
		t.Fatalf("staff downloaded a draft: %s", got)
	}
	if strings.Contains(sheet(other), "Sam Lee") {
		t.Fatal("another business downloaded this schedule")
	}

	// Staff see nothing until it's published, and can't change it.
	if body := samB.page("/schedule?week=" + week); strings.Contains(body, "9am – 5pm") || strings.Contains(body, "Add shift") {
		t.Fatal("drafts and editing should be hidden from staff")
	}
	samB.expect(http.MethodPost, "/schedule/publish", url.Values{"week": {week}}, "/schedule", "err", "forbidden")
	// Only Monday and Tuesday are staffed: the other days are acknowledged
	// as closed (#429).
	closed := url.Values{"week": {week}}
	for _, d := range []string{"09", "10", "11", "12", "13"} {
		closed.Add("ack", "empty-day:2030-01-"+d)
	}
	office.expect(http.MethodPost, "/schedule/publish", closed, "/schedule", "msg", "published")
	office.expect(http.MethodPost, "/schedule/publish", closed, "/schedule", "msg", "nothing")
	if body := samB.page("/schedule?week=" + week); !strings.Contains(body, "9am – 5pm") || !strings.Contains(body, "10pm – 6am") {
		t.Fatal("staff should see the published week")
	}
	if got := sheet(samB); !strings.Contains(got, "Sam Lee,9am - 5pm (Cashier),") {
		t.Fatalf("staff sheet after publishing: %s", got)
	}

	// Editing puts a shift back in draft; overlaps are flagged.
	var samShift int
	if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE staff_id = $1`, sam).Scan(&samShift); err != nil {
		t.Fatal(err)
	}
	edit := "/schedule/shifts/" + strconv.Itoa(samShift) + "/edit"
	if body := office.page(edit); !strings.Contains(body, `value="09:00"`) || !strings.Contains(body, "Save shift") {
		t.Fatal("the edit form should be prefilled")
	}
	office.expect(http.MethodPost, edit, url.Values{"staff": {strconv.Itoa(sam)}, "date": {"2030-01-07"}, "start": {"10:00"}, "end": {"18:00"}, "position": {"Cashier"}}, "/schedule", "msg", "updated")
	if body := samB.page("/schedule?week=" + week); strings.Contains(body, "10am – 6pm") {
		t.Fatal("an edited shift should be hidden from staff until republished")
	}
	add(sam, "2030-01-07", "16:00", "20:00", "")
	if !strings.Contains(office.page("/schedule?week="+week), "Overlapping shifts") {
		t.Fatal("overlapping shifts should be flagged")
	}
	if other.do(http.MethodGet, edit, nil).Header().Get("Location") != "/schedule?err=missing" {
		t.Fatal("another business should not open this shift")
	}
	other.expect(http.MethodPost, "/schedule/shifts/"+strconv.Itoa(samShift)+"/delete", url.Values{"week": {week}}, "/schedule", "err", "missing")

	// Copy last week into the next one, keeping local times, once.
	office.expect(http.MethodPost, "/schedule/copy", url.Values{"week": {"2030-01-14"}}, "/schedule", "msg", "copied")
	office.expect(http.MethodPost, "/schedule/copy", url.Values{"week": {"2030-01-14"}}, "/schedule", "msg", "nocopy")
	next := office.page("/schedule?week=2030-01-14")
	if !strings.Contains(next, "10am – 6pm") || !strings.Contains(next, "10pm – 6am") || !strings.Contains(next, "3 not published") {
		t.Fatal("next week should have copies of last week's shifts as drafts")
	}

	// Delete.
	office.expect(http.MethodPost, "/schedule/shifts/"+strconv.Itoa(samShift)+"/delete", url.Values{"week": {week}}, "/schedule", "msg", "deleted")

	// Someone who left is not scheduled again (#703): no new shift, no copy,
	// but their existing shift can still be edited.
	if _, err := pool.Exec(ctx, `UPDATE staff SET status = 'inactive' WHERE id = $1`, alex); err != nil {
		t.Fatal(err)
	}
	if rec := office.do(http.MethodPost, "/schedule/shifts", url.Values{"staff": {strconv.Itoa(alex)}, "date": {"2030-01-21"},
		"start": {"09:00"}, "end": {"17:00"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a shift for inactive staff: got %d", rec.Code)
	}
	var alexNext int
	if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE staff_id = $1 AND starts_at >= '2030-01-14' ORDER BY starts_at LIMIT 1`, alex).Scan(&alexNext); err != nil {
		t.Fatal(err)
	}
	office.expect(http.MethodPost, "/schedule/shifts/"+strconv.Itoa(alexNext)+"/edit", url.Values{"staff": {strconv.Itoa(alex)}, "date": {"2030-01-15"},
		"start": {"21:00"}, "end": {"05:00"}, "position": {"Overnight stock"}}, "/schedule", "msg", "updated")
	if _, err := pool.Exec(ctx, `DELETE FROM shifts WHERE staff_id = $1 AND starts_at >= '2030-01-14'`, sam); err != nil {
		t.Fatal(err)
	}
	// Last week now has only Alex's shift: nothing to copy, and saying so.
	office.expect(http.MethodPost, "/schedule/copy", url.Values{"week": {"2030-01-21"}}, "/schedule", "msg", "nocopy")
	var copied int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM shifts WHERE starts_at >= '2030-01-21'`).Scan(&copied); err != nil || copied != 0 {
		t.Fatalf("copy scheduled someone who left: %d shifts (%v)", copied, err)
	}

	// My Day shows the person's next published shifts.
	soon := time.Now().Add(2 * time.Hour).Truncate(time.Hour)
	if _, err := pool.Exec(ctx, `INSERT INTO shifts (workspace_id, staff_id, starts_at, ends_at, position, published_at)
		VALUES ($1, $2, $3, $4, 'Opening', NOW()), ($1, $2, $5, $6, 'Draft only', NULL)`,
		owner.Workspace.ID, sam, soon, soon.Add(4*time.Hour), soon.Add(24*time.Hour), soon.Add(28*time.Hour)); err != nil {
		t.Fatal(err)
	}
	day := samB.page("/myday")
	if !strings.Contains(day, "Your shifts") || !strings.Contains(day, "Opening") || strings.Contains(day, "Draft only") {
		t.Fatal("My Day should list the next published shifts only")
	}
	if strings.Contains(other.page("/schedule?week="+week), "Sam Lee") {
		t.Fatal("another business saw this team")
	}
}

func scheduleTokenHash(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}
