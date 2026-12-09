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

func TestCashDrawerOwnerWorkflow(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dsn, "e2e_cash_drawer")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "cash-drawer@example.test")
	owner.Role = domain.RoleOwner
	owner.Workspace.TimeZone = "UTC"
	member := owner
	member.Role = domain.RoleMember
	h := handlers.NewCashDrawerHandler(render.NewRenderer(loadTemplates(t), false), repository.NewCashDrawerStore(repository.New(pool)), time.UTC)
	send := func(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	const path = "/cash-drawer"
	if rec := send(member, http.MethodGet, path, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("member status %d", rec.Code)
	}
	opened := send(owner, http.MethodPost, path, url.Values{
		"action": {"open"}, "date": {day}, "token": {"open"}, "amount": {"100"},
	})
	if opened.Code != http.StatusSeeOther {
		t.Fatalf("open drawer status %d", opened.Code)
	}
	if rec := send(owner, http.MethodPost, path, url.Values{
		"action": {"paid_out"}, "date": {day}, "token": {"paid-out"}, "amount": {"10.50"}, "note": {"Safe drop"},
	}); rec.Code != http.StatusSeeOther {
		t.Fatalf("paid-out status %d", rec.Code)
	}
	page := send(owner, http.MethodGet, path+"?date="+day, nil)
	review := regexp.MustCompile(`name="review" value="([a-f0-9]{64})"`).FindStringSubmatch(page.Body.String())
	if page.Code != http.StatusOK || len(review) != 2 || !strings.Contains(page.Body.String(), "$89.50") {
		t.Fatalf("review status %d, token present %v", page.Code, len(review) == 2)
	}
	form := url.Values{
		"action": {"close"}, "date": {day}, "token": {"close"}, "review": {review[1]},
		"counted-cash": {"89"}, "counted-card": {""},
	}
	check := send(owner, http.MethodPost, path, form)
	if check.Code != http.StatusUnprocessableEntity || !strings.Contains(check.Body.String(), "explain why the drawer is over or short") {
		t.Fatalf("missing variance note status %d", check.Code)
	}
	form.Set("note", "Fifty cents short")
	if rec := send(owner, http.MethodPost, path, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("close status %d", rec.Code)
	}
	fin := send(owner, http.MethodGet, path+"?date="+day, nil).Body.String()
	for _, want := range []string{"Closed by cash-drawer@example.test", "Fifty cents short", "Safe drop", "$89.50"} {
		if !strings.Contains(fin, want) {
			t.Errorf("closed drawer missing %q", want)
		}
	}
}
