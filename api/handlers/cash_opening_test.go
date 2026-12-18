package handlers

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// fakeOpening plays the drawer store for the opening adjustment page. Like
// the real one it posts at most once and refuses a changed amount; it
// records the workspace and actor each call came with.
type fakeOpening struct {
	state    repository.CashOpening
	posts    int
	gotWS    []int
	gotActor int
	gotCents int64
	roleErr  bool
}

func (f *fakeOpening) CashOpening(_ context.Context, ws int) (repository.CashOpening, error) {
	f.gotWS = append(f.gotWS, ws)
	return f.state, nil
}

func (f *fakeOpening) AdjustCashOpening(_ context.Context, ws, actor int, cents int64) (repository.CashOpening, error) {
	f.gotWS, f.gotActor, f.gotCents = append(f.gotWS, ws), actor, cents
	if f.roleErr {
		return repository.CashOpening{}, repository.ErrDrawerRole
	}
	if f.state.Adjusted {
		return f.state, nil
	}
	if cents != f.state.HistoryCents {
		return repository.CashOpening{}, repository.ErrOpeningChanged
	}
	f.posts++
	f.state.HistoryCents, f.state.Adjusted = 0, true
	return f.state, nil
}

func openingPage(t *testing.T, f *fakeOpening) *CashOpeningHandler {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	return NewCashOpeningHandler(render.NewRenderer(tpl, false), f)
}

func openingAccount(role string) domain.Account {
	return domain.Account{User: domain.User{ID: 7, Email: role + "@example.test"}, Workspace: &domain.Workspace{ID: 3, Name: "Shop"}, Role: role}
}

func sendOpening(h http.Handler, acct domain.Account, method string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, CashOpeningPath, strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec
}

func eighty() *fakeOpening {
	return &fakeOpening{state: repository.CashOpening{Anchor: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), HistoryCents: 8_000}}
}

func TestCashOpeningShowsTheAmountForReview(t *testing.T) {
	f := eighty()
	h := openingPage(t, f)
	rec := sendOpening(h, openingAccount(domain.RoleOwner), http.MethodGet, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "$80.00") || !strings.Contains(body, `name="reviewed_cents" value="8000"`) ||
		!strings.Contains(body, "Confirm opening adjustment") {
		t.Fatalf("owner review: %d\n%s", rec.Code, body)
	}
	if f.posts != 0 {
		t.Fatal("viewing posted an adjustment")
	}
	// An administrator can read it but is not offered the confirmation.
	rec = sendOpening(h, openingAccount(domain.RoleAdmin), http.MethodGet, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Confirm opening adjustment") ||
		!strings.Contains(rec.Body.String(), "Only the owner can confirm") {
		t.Fatalf("admin review: %d", rec.Code)
	}
}

func TestCashOpeningRoleRefusal(t *testing.T) {
	f := eighty()
	h := openingPage(t, f)
	form := url.Values{"reviewed_cents": {"8000"}}
	if rec := sendOpening(h, openingAccount(domain.RoleMember), http.MethodGet, nil); rec.Code != http.StatusForbidden {
		t.Errorf("member GET: %d", rec.Code)
	}
	if rec := sendOpening(h, openingAccount(domain.RoleMember), http.MethodPost, form); rec.Code != http.StatusForbidden {
		t.Errorf("member POST: %d", rec.Code)
	}
	if rec := sendOpening(h, openingAccount(domain.RoleAdmin), http.MethodPost, form); rec.Code != http.StatusForbidden {
		t.Errorf("admin POST: %d", rec.Code)
	}
	signedOut := httptest.NewRecorder()
	h.ServeHTTP(signedOut, httptest.NewRequest(http.MethodGet, CashOpeningPath, nil))
	if signedOut.Code != http.StatusForbidden {
		t.Errorf("no account: %d", signedOut.Code)
	}
	// The store refusing the actor (not the owner of that workspace) is a 403, not a 500.
	f.roleErr = true
	if rec := sendOpening(h, openingAccount(domain.RoleOwner), http.MethodPost, form); rec.Code != http.StatusForbidden {
		t.Errorf("store role refusal: %d", rec.Code)
	}
	if f.posts != 0 {
		t.Fatalf("a refused request posted %d times", f.posts)
	}
}

func TestCashOpeningUsesOnlyTheSignedInWorkspace(t *testing.T) {
	f := eighty()
	h := openingPage(t, f)
	form := url.Values{"reviewed_cents": {"8000"}, "workspace_id": {"99"}, "workspace": {"99"}}
	if rec := sendOpening(h, openingAccount(domain.RoleOwner), http.MethodPost, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirm: %d", rec.Code)
	}
	if len(f.gotWS) == 0 {
		t.Fatal("store never called")
	}
	for _, ws := range f.gotWS {
		if ws != 3 {
			t.Fatalf("store called for workspace %d, want only the signed-in workspace 3", ws)
		}
	}
	if f.gotActor != 7 {
		t.Errorf("actor %d, want 7", f.gotActor)
	}
}

func TestCashOpeningSuccessPostsOnceAndDoubleConfirmIsRefused(t *testing.T) {
	f := eighty()
	h := openingPage(t, f)
	owner := openingAccount(domain.RoleOwner)
	form := url.Values{"reviewed_cents": {strconv.Itoa(8_000)}}
	first := sendOpening(h, owner, http.MethodPost, form)
	if first.Code != http.StatusSeeOther || first.Header().Get("Location") != CashOpeningPath {
		t.Fatalf("first confirm: %d %q", first.Code, first.Header().Get("Location"))
	}
	if f.posts != 1 || f.gotCents != 8_000 {
		t.Fatalf("posts %d, confirmed %d", f.posts, f.gotCents)
	}
	second := sendOpening(h, owner, http.MethodPost, form)
	if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "already confirmed") {
		t.Fatalf("second confirm: %d", second.Code)
	}
	if f.posts != 1 {
		t.Fatalf("double confirm posted %d times, want 1", f.posts)
	}
	done := sendOpening(h, owner, http.MethodGet, nil)
	if done.Code != http.StatusOK || !strings.Contains(done.Body.String(), "opening adjustment is confirmed") ||
		strings.Contains(done.Body.String(), "Confirm opening adjustment") {
		t.Fatalf("after confirm: %d", done.Code)
	}
}

func TestCashOpeningChangedAmountAndBadInputPostNothing(t *testing.T) {
	f := eighty()
	h := openingPage(t, f)
	owner := openingAccount(domain.RoleOwner)
	if rec := sendOpening(h, owner, http.MethodPost, url.Values{"reviewed_cents": {"7999"}}); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "$80.00") {
		t.Errorf("stale amount: %d", rec.Code)
	}
	for _, bad := range []string{"", "eighty", "80.00"} {
		if rec := sendOpening(h, owner, http.MethodPost, url.Values{"reviewed_cents": {bad}}); rec.Code != http.StatusBadRequest {
			t.Errorf("reviewed_cents %q: %d", bad, rec.Code)
		}
	}
	f.state.HistoryCents = 0
	if rec := sendOpening(h, owner, http.MethodPost, url.Values{"reviewed_cents": {"0"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("nothing to adjust: %d", rec.Code)
	}
	if f.posts != 0 {
		t.Fatalf("posted %d times", f.posts)
	}
	if rec := sendOpening(h, owner, http.MethodDelete, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", rec.Code)
	}
}
