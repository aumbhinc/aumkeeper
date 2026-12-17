package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// #841 (gap 2b of #547): a blank create form carries no record id, so
// before the business binding it saved into whichever business the
// session had at submit time. Each signed-in page now names its business
// (a hidden _business field in every POST form, a header on script
// writes). Here, blank forms rendered for business A are posted after the
// browser's session moved to business B: each is refused with 409 and
// neither business changes. The controls show the same payloads save with
// B's own binding, and that a post with no binding (a page rendered before
// this change) keeps the old behavior. All records are synthetic.
func TestBusinessBindingStopsBlankFormsCrossingBusinesses(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_business_binding")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	a := newAccount(t, ctx, pool, "binding-a@example.test")
	b := newAccount(t, ctx, pool, "binding-b@example.test")
	wsA, wsB := a.Workspace.ID, b.Workspace.ID
	token := func(u domain.User, n string) string {
		t.Helper()
		tok := strings.Repeat("b", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	tokenA, tokenB := token(a.User, "A"), token(b.User, "B")
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	jar := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tokenA}}

	// Every POST form on A's create pages carries A's binding, and the page
	// loads the script that binds its fetch and XHR writes.
	postForm := regexp.MustCompile(`(?is)<form\b[^>]*method\s*=\s*["']?post[^>]*>`)
	bound := `<input type="hidden" name="_business" value="` + itoa(wsA) + `">`
	for _, path := range []string{"/addcustomer", "/ledger", "/data"} {
		body := jar.page(path)
		forms := postForm.FindAllStringIndex(body, -1)
		if len(forms) == 0 {
			t.Fatalf("%s has no POST form", path)
		}
		for _, f := range forms {
			if !strings.HasPrefix(body[f[1]:], bound) {
				t.Errorf("%s: form %q does not carry A's binding", path, body[f[0]:f[1]])
			}
		}
		if !strings.Contains(body, `src="/static/js/business-binding.js?v=1" data-business="`+itoa(wsA)+`"`) {
			t.Errorf("%s does not load the business binding script for A", path)
		}
	}

	// The browser's session moves to business B. A's forms are still open.
	jar.cookies[handlers.SessionCookie] = tokenB

	type snapshot struct {
		customers, ledger int
		zone              string
	}
	take := func(ws int) (s snapshot) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM customers WHERE workspace_id = $1),
			(SELECT count(*) FROM ledger_entries WHERE workspace_id = $1),
			(SELECT COALESCE(time_zone, '') FROM workspaces WHERE id = $1)`, ws).Scan(&s.customers, &s.ledger, &s.zone); err != nil {
			t.Fatal(err)
		}
		return s
	}
	beforeA, beforeB := take(wsA), take(wsB)

	today := time.Now().UTC().Format(time.DateOnly)
	posts := []struct {
		name, path string
		form       url.Values
	}{
		{"new customer", "/addcustomer", url.Values{"firstName": {"Stale"}, "lastName": {"Form"}, "status": {domain.CustomerActive}}},
		{"new expense", "/ledger", url.Values{"kind": {"expense"}, "date": {today}, "amount": {"12.50"}, "category": {"Supplies"}, "description": {"Stale form"}}},
		{"time zone setting", "/data/time-zone", url.Values{"time_zone": {"Pacific/Honolulu"}}},
	}
	with := func(form url.Values, ws string) url.Values {
		out := url.Values{}
		for k, v := range form {
			out[k] = v
		}
		if ws != "" {
			out.Set(render.BusinessField, ws)
		}
		return out
	}
	for _, p := range posts {
		rec := jar.do(http.MethodPost, p.path, with(p.form, itoa(wsA)))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Nothing was saved") {
			t.Errorf("%s rendered for A, posted with B's session: got %d %q, want 409", p.name, rec.Code, rec.Body.String())
		}
	}

	// A script write from A's page names A in the header instead.
	req := httptest.NewRequest(http.MethodPost, "https://app.test/ledger", strings.NewReader(posts[1].form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://app.test")
	req.Header.Set(render.BusinessHeader, itoa(wsA))
	req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: tokenB})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("script write from A's page with B's session: got %d, want 409", rec.Code)
	}

	if got := take(wsA); got != beforeA {
		t.Errorf("business A changed: before %+v, after %+v", beforeA, got)
	}
	if got := take(wsB); got != beforeB {
		t.Errorf("business B took a write meant for A: before %+v, after %+v", beforeB, got)
	}

	// Control: B's own binding saves each form in B.
	for _, p := range posts {
		if rec := jar.do(http.MethodPost, p.path, with(p.form, itoa(wsB))); rec.Code != http.StatusSeeOther {
			t.Errorf("control, %s with B's own binding: got %d %q", p.name, rec.Code, rec.Body.String())
		}
	}
	afterB := take(wsB)
	if afterB.customers != beforeB.customers+1 || afterB.ledger != beforeB.ledger+1 || afterB.zone != "Pacific/Honolulu" {
		t.Errorf("control: B's own forms should have saved: before %+v, after %+v", beforeB, afterB)
	}

	// No binding (a page rendered before this change): the old behavior,
	// saved into the session's business, for one release.
	if rec := jar.do(http.MethodPost, "/addcustomer", posts[0].form); rec.Code != http.StatusSeeOther {
		t.Errorf("unbound legacy post: got %d", rec.Code)
	}
	if got := take(wsB); got.customers != afterB.customers+1 {
		t.Errorf("unbound legacy post should save into B: %+v", got)
	}
	if got := take(wsA); got != beforeA {
		t.Errorf("business A changed by the controls: %+v", got)
	}
}
