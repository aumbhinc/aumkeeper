package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// In-app feedback: anyone signed in can send it; only AumKeeper's own
// team (ADMIN_EMAILS) sees the inbox and triages it.
func TestFeedbackLoop(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_feedback")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewFeedbackService(repository.NewFeedbackRepository(repository.New(pool)), nil, "",
		[]string{"Team@AumKeeper.test"}, "https://app.test")
	h := handlers.NewFeedbackHandler(render.NewRenderer(loadTemplates(t), false), svc)

	member := newAccount(t, ctx, pool, "ann@shop.test")
	member.Role = domain.RoleMember
	team := newAccount(t, ctx, pool, "team@aumkeeper.test")

	do := func(acct domain.Account, method, target string, form url.Values, asJSON bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if asJSON {
			req.Header.Set("Accept", "application/json")
		}
		req.Header.Set("User-Agent", "TestPhone/1.0")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}

	// Sending: JSON for the in-page form, a redirect back without JS.
	rec := do(member, http.MethodPost, "/feedback", url.Values{"kind": {"problem"}, "message": {"  The timesheet total looks off  "}, "page": {"/timesheet?week=2"}}, true)
	var reply struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	json.Unmarshal(rec.Body.Bytes(), &reply)
	if rec.Code != http.StatusOK || !reply.OK {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	if loc := do(member, http.MethodPost, "/feedback", url.Values{"kind": {"idea"}, "message": {"Dark mode for reports"}, "page": {"/executive"}}, false).Header().Get("Location"); loc != "/executive" {
		t.Errorf("no-JS redirect: %q", loc)
	}
	// The page is kept only as an app path.
	do(member, http.MethodPost, "/feedback", url.Values{"kind": {"praise"}, "message": {"Love the scorecards"}, "page": {"https://evil.test/x"}}, true)

	for _, bad := range []url.Values{
		{"kind": {"problem"}, "message": {"   "}},
		{"kind": {"rant"}, "message": {"hello"}},
		{"kind": {"idea"}, "message": {strings.Repeat("a", services.FeedbackMessageMax+1)}},
	} {
		if rec := do(member, http.MethodPost, "/feedback", bad, true); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("invalid feedback %v: %d", bad["kind"], rec.Code)
		}
	}

	var page, ua, email, ws string
	pool.QueryRow(ctx, "SELECT page, user_agent, user_email, workspace_name FROM feedback WHERE kind = 'problem'").Scan(&page, &ua, &email, &ws)
	if page != "/timesheet?week=2" || ua != "TestPhone/1.0" || email != "ann@shop.test" || ws != member.Workspace.Name {
		t.Errorf("saved context: %q %q %q %q", page, ua, email, ws)
	}
	var evil string
	pool.QueryRow(ctx, "SELECT page FROM feedback WHERE kind = 'praise'").Scan(&evil)
	if evil != "" {
		t.Errorf("full URLs must not be stored as the page: %q", evil)
	}

	// The inbox is for the team only.
	if rec := do(member, http.MethodGet, "/admin/feedback", nil, false); rec.Code != http.StatusNotFound {
		t.Errorf("customer on the inbox: %d", rec.Code)
	}
	inbox := do(team, http.MethodGet, "/admin/feedback", nil, false).Body.String()
	for _, want := range []string{"The timesheet total looks off", "Dark mode for reports", "ann@shop.test", "/timesheet?week=2"} {
		if !strings.Contains(inbox, want) {
			t.Errorf("inbox missing %q", want)
		}
	}

	// Triage: status, linked issue, note.
	var id int
	pool.QueryRow(ctx, "SELECT id FROM feedback WHERE kind = 'problem'").Scan(&id)
	target := "/admin/feedback/" + strconv.Itoa(id)
	if rec := do(member, http.MethodPost, target, url.Values{"status": {"done"}}, false); rec.Code != http.StatusNotFound {
		t.Errorf("customer triaging: %d", rec.Code)
	}
	if loc := do(team, http.MethodPost, target, url.Values{"status": {"planned"}, "issue_url": {"javascript:alert(1)"}}, false).Header().Get("Location"); !strings.Contains(loc, "err=link") {
		t.Errorf("unsafe issue link: %q", loc)
	}
	if loc := do(team, http.MethodPost, target, url.Values{"status": {"planned"}, "issue_url": {"https://github.com/aumbhinc/aumkeeper/issues/99"}, "note": {"Replied Dec 8"}}, false).Header().Get("Location"); !strings.Contains(loc, "saved=1") {
		t.Fatalf("triage: %q", loc)
	}
	var status, issue, note string
	pool.QueryRow(ctx, "SELECT status, issue_url, team_note FROM feedback WHERE id = $1", id).Scan(&status, &issue, &note)
	if status != "planned" || !strings.HasSuffix(issue, "/issues/99") || note != "Replied Dec 8" {
		t.Errorf("after triage: %s %s %s", status, issue, note)
	}
	if planned := do(team, http.MethodGet, "/admin/feedback?status=planned", nil, false).Body.String(); !strings.Contains(planned, "The timesheet total looks off") || strings.Contains(planned, "Dark mode for reports") {
		t.Error("status filter")
	}

	// Too much feedback from one person in an hour is turned away politely.
	for i := 0; i < 25; i++ {
		rec = do(member, http.MethodPost, "/feedback", url.Values{"kind": {"idea"}, "message": {"again " + strconv.Itoa(i)}}, true)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("rate limit: %d", rec.Code)
	}
}
