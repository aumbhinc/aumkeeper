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
	form.Set("action", "review")
	preview := send(owner, http.MethodPost, path, form)
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "Review closeout") ||
		!strings.Contains(preview.Body.String(), "$0.50 short") {
		t.Fatalf("preview status %d, missing variance preview", preview.Code)
	}
	openPage := send(owner, http.MethodGet, path+"?date="+day, nil)
	if !strings.Contains(openPage.Body.String(), "Review counts") {
		t.Fatal("preview should leave the drawer open")
	}

	form.Set("action", "edit-counts")
	edit := send(owner, http.MethodPost, path, form)
	if edit.Code != http.StatusOK || !strings.Contains(edit.Body.String(), `value="89.00"`) ||
		!strings.Contains(edit.Body.String(), "Review counts") {
		t.Fatalf("edit status %d, missing previously counted cash", edit.Code)
	}

	form.Set("action", "close")
	check := send(owner, http.MethodPost, path, form)
	if check.Code != http.StatusUnprocessableEntity || !strings.Contains(check.Body.String(), "explain why the drawer is over or short") {
		t.Fatalf("missing variance note status %d", check.Code)
	}
	form.Set("note", "Fifty cents short")
	if rec := send(owner, http.MethodPost, path, url.Values{
		"action": {"paid_in"}, "date": {day}, "token": {"paid-in"}, "amount": {"0.50"}, "note": {"Change added"},
	}); rec.Code != http.StatusSeeOther {
		t.Fatalf("paid-in status %d", rec.Code)
	}
	if rec := send(owner, http.MethodPost, path, form); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "Review counts") || strings.Contains(rec.Body.String(), `value="89.00"`) {
		t.Fatalf("stale close status %d, counts should be cleared", rec.Code)
	}
	current := send(owner, http.MethodGet, path+"?date="+day, nil)
	review = regexp.MustCompile(`name="review" value="([a-f0-9]{64})"`).FindStringSubmatch(current.Body.String())
	if len(review) != 2 {
		t.Fatal("missing updated drawer review")
	}
	form.Set("review", review[1])
	form.Set("counted-cash", "89.50")
	if rec := send(owner, http.MethodPost, path, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("close status %d", rec.Code)
	}
	fin := send(owner, http.MethodGet, path+"?date="+day, nil).Body.String()
	for _, want := range []string{"Closed by cash-drawer@example.test", "Fifty cents short", "Safe drop", "$89.50", "$0.50 short", "Closeout record"} {
		if !strings.Contains(fin, want) {
			t.Errorf("closed drawer missing %q", want)
		}
	}
}
