package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Inviting people to a workspace, end to end.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestTeamInvitations(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_team")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repos := repository.New(pool)
	mailer := &captureMailer{}
	onboarding := services.NewOnboardingService(repository.NewAccountRepository(repos), mailer)
	team := services.NewTeamService(repository.NewTeamRepository(repos), onboarding, mailer)
	staffSvc := services.NewStaffService(repository.NewStaffRepository(repos))
	r := render.NewRenderer(loadTemplates(t), false)

	mux := http.NewServeMux()
	auth := handlers.NewOnboardingHandler(r, onboarding, "https://app.test", false)
	teamH := handlers.NewTeamHandler(r, team, "https://app.test", false)
	protect := func(h http.Handler) http.Handler { return handlers.RequireWorkspace(onboarding, h) }
	mux.Handle("/auth/", auth)
	mux.Handle("/onboarding", auth)
	mux.Handle("/dashboard", protect(handlers.NewDashboardHandler(r)))
	mux.Handle("/staffs", protect(handlers.NewStaffsHandler(r, staffSvc)))
	mux.Handle("/team", protect(teamH))
	mux.Handle("/team/", protect(teamH))
	mux.Handle("/invite", teamH)

	do := func(cookie *http.Cookie, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	sessionOf := func(rec *httptest.ResponseRecorder) *http.Cookie {
		t.Helper()
		for _, c := range rec.Result().Cookies() {
			if c.Name == handlers.SessionCookie && c.Value != "" {
				return c
			}
		}
		t.Fatalf("no session cookie (status %d)", rec.Code)
		return nil
	}
	lastToken := func(path string) string {
		t.Helper()
		body := mailer.sent[len(mailer.sent)-1].Body
		prefix := "https://app.test" + path + "?token="
		i := strings.Index(body, prefix)
		if i < 0 {
			t.Fatalf("no %s link in:\n%s", path, body)
		}
		return strings.Fields(body[i+len(prefix):])[0]
	}
	signUp := func(email, business string) *http.Cookie {
		t.Helper()
		do(nil, http.MethodPost, "/auth/start", url.Values{"email": {email}})
		c := sessionOf(do(nil, http.MethodPost, "/auth/verify", url.Values{"token": {lastToken("/auth/verify")}}))
		if business != "" {
			do(c, http.MethodPost, "/onboarding", url.Values{
				"fullName": {"Owner " + business}, "businessName": {business},
				"industry": {"Retail"}, "teamSize": {"Just me"}, "state": {"Ohio"},
			})
		}
		return c
	}
	invite := func(c *http.Cookie, email, role string) string {
		t.Helper()
		return do(c, http.MethodPost, "/team/invite", url.Values{"email": {email}, "role": {role}}).Header().Get("Location")
	}
	inviteID := func(email string) string {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, "SELECT id FROM invitations WHERE email = $1 AND accepted_at IS NULL", email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(id)
	}

	alice := signUp("alice@example.com", "Alice Bakery")

	body := do(alice, http.MethodGet, "/team", nil).Body.String()
	for _, want := range []string{`data-member="alice@example.com"`, `badge owner`, `action="/team/invite"`, "No pending invitations."} {
		if !strings.Contains(body, want) {
			t.Errorf("owner team page missing %q", want)
		}
	}

	if loc := invite(alice, "nope", "member"); !strings.Contains(loc, "err=email") {
		t.Errorf("bad email: %q", loc)
	}
	if loc := invite(alice, "x@example.com", "owner"); !strings.Contains(loc, "err=role") || !strings.Contains(loc, "email=x%40example.com") {
		t.Errorf("owner role must be refused and keep the email: %q", loc)
	}

	// Invite Carol as a member.
	if loc := invite(alice, "Carol@Example.com", "member"); loc != "/team?msg=sent" {
		t.Fatalf("invite carol: %q", loc)
	}
	m := mailer.sent[len(mailer.sent)-1]
	if m.To != "carol@example.com" || !strings.Contains(m.Subject, "Alice Bakery") || !strings.Contains(m.Body, "as a member") {
		t.Fatalf("invite email: %+v", m)
	}
	carolToken := lastToken("/invite")
	if !strings.Contains(do(alice, http.MethodGet, "/team", nil).Body.String(), `data-invite="carol@example.com"`) {
		t.Error("pending invite not listed")
	}

	// Opening the link shows a Join button and does not use it.
	rec := do(nil, http.MethodGet, "/invite?token="+carolToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Join Alice Bakery") ||
		rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("invite page: %d\n%s", rec.Code, rec.Body.String())
	}

	rec = do(nil, http.MethodPost, "/invite", url.Values{"token": {carolToken}})
	if loc := rec.Header().Get("Location"); loc != "/dashboard?joined=1" {
		t.Fatalf("accept: %d %q", rec.Code, loc)
	}
	carol := sessionOf(rec)
	if rec := do(nil, http.MethodPost, "/invite", url.Values{"token": {carolToken}}); rec.Code != http.StatusBadRequest {
		t.Errorf("reused invite: %d", rec.Code)
	}
	if body := do(carol, http.MethodGet, "/dashboard?joined=1", nil).Body.String(); !strings.Contains(body, "Welcome to Alice Bakery.") {
		t.Error("dashboard should welcome the new member")
	}
	if rec := do(carol, http.MethodGet, "/staffs", nil); rec.Code != http.StatusOK {
		t.Errorf("member staff page: %d", rec.Code)
	}

	// Members see the team but cannot invite.
	body = do(carol, http.MethodGet, "/team", nil).Body.String()
	if !strings.Contains(body, `data-member="carol@example.com"`) || strings.Contains(body, `action="/team/invite"`) {
		t.Error("member team page: should list carol and hide the invite form")
	}
	if loc := invite(carol, "eve@example.com", "member"); !strings.Contains(loc, "err=forbidden") {
		t.Errorf("member invite: %q", loc)
	}

	// Revoke: the link stops working.
	invite(alice, "dave@example.com", "admin")
	daveToken := lastToken("/invite")
	daveID := inviteID("dave@example.com")
	if loc := do(carol, http.MethodPost, "/team/revoke", url.Values{"id": {daveID}}).Header().Get("Location"); !strings.Contains(loc, "err=forbidden") {
		t.Errorf("member revoke: %q", loc)
	}
	bob := signUp("bob@example.com", "Bob Garage")
	if loc := do(bob, http.MethodPost, "/team/revoke", url.Values{"id": {daveID}}).Header().Get("Location"); !strings.Contains(loc, "err=notfound") {
		t.Errorf("other workspace revoke: %q", loc)
	}
	if loc := do(alice, http.MethodPost, "/team/revoke", url.Values{"id": {daveID}}).Header().Get("Location"); loc != "/team?msg=revoked" {
		t.Errorf("revoke: %q", loc)
	}
	if rec := do(nil, http.MethodGet, "/invite?token="+daveToken, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("revoked invite page: %d", rec.Code)
	}

	// People who already have a workspace cannot be invited.
	if loc := invite(alice, "bob@example.com", "member"); !strings.Contains(loc, "err=member") {
		t.Errorf("invite existing owner: %q", loc)
	}
	// ...and if they made one after being invited, accepting is refused.
	invite(alice, "frank@example.com", "member")
	frankToken := lastToken("/invite")
	signUp("frank@example.com", "Frank Farm")
	if rec := do(nil, http.MethodPost, "/invite", url.Values{"token": {frankToken}}); rec.Code != http.StatusConflict {
		t.Errorf("accept with existing workspace: %d", rec.Code)
	}

	// Inviting the same email again replaces the old link (resend).
	invite(alice, "gina@example.com", "member")
	oldGina := lastToken("/invite")
	invite(alice, "gina@example.com", "admin")
	newGina := lastToken("/invite")
	if rec := do(nil, http.MethodGet, "/invite?token="+oldGina, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("old link after resend: %d", rec.Code)
	}
	rec = do(nil, http.MethodPost, "/invite", url.Values{"token": {newGina}})
	gina := sessionOf(rec)
	if !strings.Contains(do(gina, http.MethodGet, "/team", nil).Body.String(), `action="/team/invite"`) {
		t.Error("admin should see the invite form")
	}

	// Only the owner can invite or cancel admins; admins handle members.
	ginaPage := do(gina, http.MethodGet, "/team", nil).Body.String()
	if strings.Contains(ginaPage, `<option value="admin"`) {
		t.Error("admin should not be offered the Admin role")
	}
	if !strings.Contains(do(alice, http.MethodGet, "/team", nil).Body.String(), `<option value="admin"`) {
		t.Error("owner should be offered the Admin role")
	}
	if loc := invite(gina, "hal@example.com", "admin"); !strings.Contains(loc, "err=owneronly") {
		t.Errorf("admin inviting an admin: %q", loc)
	}
	if loc := invite(gina, "hal@example.com", "member"); loc != "/team?msg=sent" {
		t.Errorf("admin inviting a member: %q", loc)
	}
	invite(alice, "ivy@example.com", "admin")
	ivyID := inviteID("ivy@example.com")
	if strings.Contains(do(gina, http.MethodGet, "/team", nil).Body.String(), `value="`+ivyID+`"`) {
		t.Error("admin should not get a Cancel button for an admin invite")
	}
	if loc := do(gina, http.MethodPost, "/team/revoke", url.Values{"id": {ivyID}}).Header().Get("Location"); !strings.Contains(loc, "err=owneronly") {
		t.Errorf("admin cancelling an admin invite: %q", loc)
	}
	if loc := do(gina, http.MethodPost, "/team/revoke", url.Values{"id": {inviteID("hal@example.com")}}).Header().Get("Location"); loc != "/team?msg=revoked" {
		t.Errorf("admin cancelling a member invite: %q", loc)
	}
	if loc := do(alice, http.MethodPost, "/team/revoke", url.Values{"id": {ivyID}}).Header().Get("Location"); loc != "/team?msg=revoked" {
		t.Errorf("owner cancelling an admin invite: %q", loc)
	}

	var members int
	pool.QueryRow(ctx, `SELECT count(*) FROM workspace_members m JOIN workspaces w ON w.id = m.workspace_id WHERE w.name = 'Alice Bakery'`).Scan(&members)
	if members != 3 {
		t.Errorf("Alice Bakery should have 3 members (alice, carol, gina), got %d", members)
	}
}
