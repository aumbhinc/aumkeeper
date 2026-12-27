package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The hiring journey (#467) through the real router: an owner makes a link,
// a person applies without an account, and the owner decides. Another
// business and a team member see and change nothing.
func TestJobApplications(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_job_applications")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)
	sessions := 0
	signedIn := func(u domain.User) *browser {
		t.Helper()
		sessions++
		token := strings.Repeat("0", 42) + string(rune('a'+sessions))
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), nowPlusHour()); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	ownerAcct := newAccount(t, ctx, pool, "owner@hiring.test")
	otherAcct := newAccount(t, ctx, pool, "other@hiring.test")
	ws := ownerAcct.Workspace.ID
	memberUser, err := accounts.UpsertUser(ctx, "member@hiring.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, memberUser.ID, domain.RoleMember); err != nil {
		t.Fatal(err)
	}
	owner, other, member := signedIn(ownerAcct.User), signedIn(otherAcct.User), signedIn(memberUser)
	visitor := &browser{t: t, app: app, cookies: map[string]string{}}

	// The owner makes a link. Saving again keeps the same one.
	owner.expect(http.MethodPost, "/applicants/link", url.Values{"positions": {"Cashier\r\nCook"}}, "/applicants", "msg", "link")
	link := regexp.MustCompile(`https://app\.test(/apply/[a-z2-7]{16})"`)
	found := link.FindStringSubmatch(owner.page("/applicants"))
	if found == nil {
		t.Fatal("the page doesn't show the application link")
	}
	path := found[1]
	owner.expect(http.MethodPost, "/applicants/link", url.Values{"positions": {"Cashier\r\nCook"}, "intro": {"Evenings, $14 an hour"}, "open": {"on"}}, "/applicants", "msg", "saved")
	if again := link.FindStringSubmatch(owner.page("/applicants")); again == nil || again[1] != path {
		t.Fatal("saving changed a link that may already be shared")
	}

	// Anyone with the link can apply, once per form.
	tokenOf := regexp.MustCompile(`name="token" value="([0-9a-f]{32})"`)
	apply := func(form url.Values) int {
		t.Helper()
		page := visitor.page(path)
		if !strings.Contains(page, "Evenings, $14 an hour") {
			t.Error("the form doesn't show the owner's message")
		}
		form.Set("token", tokenOf.FindStringSubmatch(page)[1])
		code := visitor.do(http.MethodPost, path, form).Code
		if code == http.StatusCreated {
			if again := visitor.do(http.MethodPost, path, form).Code; again != http.StatusOK {
				t.Errorf("sending the same form twice: %d", again)
			}
		}
		return code
	}
	ana := url.Values{"first_name": {"Ana"}, "last_name": {"Lopez"}, "phone": {"(214) 555-0100"}, "email": {"ana@applicant.test"},
		"position": {"Cook"}, "availability": {"Weekends"}, "experience": {"Two years\r\nat a diner"}}
	if code := apply(ana); code != http.StatusCreated {
		t.Fatalf("apply: %d", code)
	}
	if code := apply(url.Values{"first_name": {"Bikash"}, "phone": {"+977 984-1234567"}, "position": {"Cashier"}}); code != http.StatusCreated {
		t.Fatalf("apply with a phone number from another country: %d", code)
	}
	if code := apply(url.Values{"first_name": {"Cam"}, "position": {"Cook"}}); code != http.StatusBadRequest {
		t.Errorf("no way to reach them: %d", code)
	}
	if code := apply(url.Values{"first_name": {"Bot"}, "phone": {"214-555-0199"}, "position": {"Cook"}, "website": {"x"}}); code != http.StatusOK {
		t.Errorf("hidden field: %d", code)
	}
	mine := `SELECT count(*) FROM job_applications WHERE workspace_id = $1`
	if n := count(mine, ws); n != 2 {
		t.Fatalf("applications stored = %d, want 2", n)
	}
	if code := visitor.do(http.MethodGet, "/apply/aaaaaaaaaaaaaaaa", nil).Code; code != http.StatusNotFound {
		t.Errorf("made-up link: %d", code)
	}
	idOf := func(name string) (id string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT id::text FROM job_applications WHERE first_name = $1`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	anaPath, bikashPath := "/applicants/"+idOf("Ana"), "/applicants/"+idOf("Bikash")

	page := owner.page("/applicants")
	for _, want := range []string{"Ana Lopez", "Weekends", "at a diner", `href="tel:&#43;12145550100"`, "To decide (2)"} {
		if !strings.Contains(page, want) {
			t.Errorf("applicants page missing %q", want)
		}
	}
	if !strings.Contains(owner.page("/staffs"), "Applicants (2 new)") {
		t.Error("the Staff page doesn't show the new applicants")
	}

	// A member, and another business with these IDs, see and change nothing.
	if code := member.do(http.MethodGet, "/applicants", nil).Code; code != http.StatusForbidden {
		t.Errorf("member reads applicants: %d", code)
	}
	if strings.Contains(member.page("/staffs"), "2 new") {
		t.Error("a member sees the applicant count")
	}
	if strings.Contains(other.page("/applicants"), "Ana") {
		t.Error("another business sees the applicant")
	}
	for _, action := range []string{"hire", "decline", "interview", "note", "delete"} {
		form := url.Values{"action": {action}, "note": {"theirs"}}
		if code := member.do(http.MethodPost, anaPath, form).Code; code != http.StatusForbidden {
			t.Errorf("member %s: %d", action, code)
		}
		other.expect(http.MethodPost, anaPath, form, "/applicants", "err", "gone")
	}
	if n := count(mine+` AND status = 'new' AND note = ''`, ws); n != 2 {
		t.Fatal("someone else changed an application")
	}
	if n := count(`SELECT count(*) FROM staff`); n != 0 {
		t.Fatalf("someone else's hire added %d staff", n)
	}

	// The owner decides: interview, a note, then hire. Hiring twice adds one.
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"interview"}}, "/applicants", "msg", "interview")
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"note"}, "note": {"Comes Tuesday"}}, "/applicants", "msg", "note")
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"hire"}}, "/staffs", "msg", "hired")
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"hire"}}, "/staffs", "", "")
	if n := count(`SELECT count(*) FROM staff s JOIN job_applications a ON a.staff_id = s.id WHERE s.workspace_id = $1 AND a.status = 'hired'
		AND s.first_name = 'Ana' AND s.last_name = 'Lopez' AND s.job_role = 'Cook' AND s.phone_number = '214-555-0100' AND s.email = 'ana@applicant.test'`, ws); n != 1 {
		t.Fatalf("Ana's staff record: %d", n)
	}
	// If linking failed after the staff record was made, Hire again finds it.
	if _, err := pool.Exec(ctx, `UPDATE job_applications SET status = 'interview', staff_id = NULL WHERE first_name = 'Ana'`); err != nil {
		t.Fatal(err)
	}
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"hire"}}, "/staffs", "msg", "hired")
	if n := count(`SELECT count(*) FROM staff WHERE workspace_id = $1`, ws); n != 1 {
		t.Fatalf("staff after hiring again = %d, want 1", n)
	}
	// Someone hired can't be declined by an old page.
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"decline"}}, "/applicants", "err", "gone")

	// Decline, reconsider, hire: a number staff records can't hold is kept in the notes.
	owner.expect(http.MethodPost, bikashPath, url.Values{"action": {"decline"}}, "/applicants", "msg", "declined")
	if !strings.Contains(owner.page("/applicants?show=declined"), "Bikash") {
		t.Error("declined list is missing them")
	}
	owner.expect(http.MethodPost, bikashPath, url.Values{"action": {"new"}, "show": {"declined"}}, "/applicants", "msg", "new")
	owner.expect(http.MethodPost, bikashPath, url.Values{"action": {"hire"}}, "/staffs", "msg", "hired")
	if n := count(`SELECT count(*) FROM staff WHERE first_name = 'Bikash' AND phone_number = '' AND notes = 'Phone: +977 984-1234567'`); n != 1 {
		t.Error("the phone number was lost")
	}

	// Deleting the application keeps the person on staff.
	owner.expect(http.MethodPost, anaPath, url.Values{"action": {"delete"}}, "/applicants", "msg", "deleted")
	if n := count(`SELECT count(*) FROM staff WHERE workspace_id = $1`, ws); n != 2 {
		t.Errorf("staff after deleting an application = %d, want 2", n)
	}

	// Closing stops applications, from a form already open too.
	open := tokenOf.FindStringSubmatch(visitor.page(path))[1]
	owner.expect(http.MethodPost, "/applicants/link", url.Values{"positions": {"Cook"}}, "/applicants", "msg", "saved")
	if !strings.Contains(visitor.page(path), "Not hiring right now") {
		t.Error("a closed link still shows the form")
	}
	if code := visitor.do(http.MethodPost, path, url.Values{"first_name": {"Late"}, "phone": {"214-555-0177"}, "position": {"Cook"}, "token": {open}}).Code; code != http.StatusConflict {
		t.Errorf("apply after closing: %d", code)
	}
	if n := count(`SELECT count(*) FROM job_applications WHERE first_name = 'Late'`); n != 0 {
		t.Error("an application was stored after closing")
	}
}

// One form can't flood an owner.
func TestJobApplicationCaps(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_job_application_caps")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ws := newAccount(t, ctx, pool, "owner@caps.test").Workspace.ID
	if err := repository.SaveHiringPage(ctx, pool, repository.HiringPage{WorkspaceID: ws, Code: "capscapscaps", Open: true}); err != nil {
		t.Fatal(err)
	}
	caps := repository.ApplicationCaps{PerBusinessPerHour: 3, PerContactPerHour: 2}
	for i, tc := range []struct {
		email string
		want  error
	}{{"a@x.test", nil}, {"A@x.test", nil}, {"a@x.test", repository.ErrApplicationLimit}, {"b@x.test", nil}, {"c@x.test", repository.ErrApplicationLimit}} {
		_, _, err := repository.CreateJobApplication(ctx, pool, repository.JobApplication{
			WorkspaceID: ws, FirstName: "A", Email: tc.email, Token: strings.Repeat("t", 16) + string(rune('a'+i))}, caps)
		if err != tc.want {
			t.Errorf("application %d from %s: %v, want %v", i, tc.email, err, tc.want)
		}
	}
}
