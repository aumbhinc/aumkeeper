package handlers

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// fakeSessions plays the engine for the sessions page: it records the
// actor and filter it was asked with, and returns fixed rows.
type fakeSessions struct {
	rows      []aum.Session
	listErr   error
	gotActor  aum.Actor
	gotFilter aum.ListFilter
	open      map[int64][]aum.Task
	objs      map[int64]aum.Objective
}

func (f *fakeSessions) List(_ context.Context, a aum.Actor, lf aum.ListFilter) ([]aum.Session, error) {
	f.gotActor, f.gotFilter = a, lf
	return f.rows, f.listErr
}

func (f *fakeSessions) Status(_ context.Context, a aum.Actor, id int64) (aum.Objective, []aum.Task, error) {
	o, ok := f.objs[id]
	if !ok {
		return aum.Objective{}, nil, aum.ErrNotFound
	}
	return o, f.open[id], nil
}

func sessionsPage(t *testing.T, f *fakeSessions) *AumSessionsHandler {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	return &AumSessionsHandler{Renderer: render.NewRenderer(tpl, false), Sessions: f}
}

func getSessions(t *testing.T, h http.Handler, acct domain.Account, target string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec.Code, rec.Body.String()
}

// Three independent sessions (#950): each shows in the sidebar with its own
// state, and opening one shows its steps without claiming unfinished work
// as done.
func TestAumSessionsPageListsAndOpensSessions(t *testing.T) {
	at := time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
	obj := func(id int64, title, status string) aum.Objective {
		return aum.Objective{ID: id, Title: title, Status: status, CreatedAt: at}
	}
	f := &fakeSessions{
		rows: []aum.Session{
			{Objective: obj(3, "Find expense savings", aum.ObjectiveSucceeded), StepsDone: 2, StepsTotal: 2},
			{Objective: obj(2, "Review inventory replenishment", aum.ObjectiveRunning), StepsDone: 1, StepsTotal: 3},
			{Objective: obj(1, "Build a premium website", aum.ObjectiveRunning), Blocked: true, StepsDone: 1, StepsTotal: 3},
		},
		objs: map[int64]aum.Objective{1: obj(1, "Build a premium website", aum.ObjectiveRunning)},
		open: map[int64][]aum.Task{1: {
			{Ref: "draft", Tool: "site_draft", Status: aum.TaskSucceeded, Attempts: 1},
			{Ref: "ok", Status: aum.TaskAwaitingApproval},
			{Ref: "publish", Tool: "site_publish", Status: aum.TaskPending, Deps: []string{"ok"}},
		}},
	}
	h := sessionsPage(t, f)
	owner := domain.Account{User: domain.User{ID: 5}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}

	code, body := getSessions(t, h, owner, "/aum/sessions?open=1&q=web")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if f.gotActor != (aum.Actor{WorkspaceID: 7, UserID: 5, Role: domain.RoleOwner}) {
		t.Errorf("actor = %+v; the business and person must come from the session", f.gotActor)
	}
	if f.gotFilter.Query != "web" || f.gotFilter.Status != "" {
		t.Errorf("filter = %+v", f.gotFilter)
	}
	for _, want := range []string{
		`class="ses-state succeeded">Done<`,
		`class="ses-state running">Working<`,
		`class="ses-state blocked">Needs approval<`,
		`href="/aum/sessions?open=1&amp;q=web" aria-current="true"`,
		`<h2>Build a premium website</h2>`,
		`1 of 3 steps done`,
		`Your approval`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	// The step after the approval has not run, so it must not say Done.
	if i := strings.Index(body, "site_publish"); i < 0 || !strings.Contains(body[i:i+120], ">Waiting<") {
		t.Errorf("the unfinished publish step should read Waiting")
	}
	if n := strings.Count(body, `class="ses-state succeeded">Done<`); n != 2 {
		t.Errorf("Done badge appears %d times, want 2 (one session, one step)", n)
	}
}

func TestAumSessionsPageFiltersAndEdges(t *testing.T) {
	owner := domain.Account{User: domain.User{ID: 5}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	member := domain.Account{User: domain.User{ID: 6}, Role: domain.RoleMember, Workspace: &domain.Workspace{ID: 7}}

	f := &fakeSessions{}
	h := sessionsPage(t, f)
	if _, body := getSessions(t, h, owner, "/aum/sessions"); !strings.Contains(body, `class="empty"`) || !strings.Contains(body, `href="/dashboard"`) {
		t.Errorf("an empty list needs a way forward")
	}
	if _, body := getSessions(t, h, member, "/aum/sessions?status=blocked"); f.gotFilter.Status != aum.SessionBlocked ||
		!strings.Contains(body, "You see the sessions you started") {
		t.Errorf("member, blocked filter: %+v", f.gotFilter)
	}
	if _, body := getSessions(t, h, owner, "/aum/sessions?status=everything"); f.gotFilter.Status != "" ||
		!strings.Contains(body, "That filter isn&#39;t available") {
		t.Errorf("unknown filter: %+v", f.gotFilter)
	}
	// Another person's or business's session is simply not there.
	if code, body := getSessions(t, h, owner, "/aum/sessions?open=99"); code != http.StatusNotFound ||
		!strings.Contains(body, "That session isn&#39;t available.") {
		t.Errorf("hidden session: %d", code)
	}
	f.listErr = aum.ErrDenied
	if code, _ := getSessions(t, h, owner, "/aum/sessions"); code != http.StatusForbidden {
		t.Errorf("a non-member got %d", code)
	}
	store := domain.Account{User: domain.User{ID: 8}, Workspace: &domain.Workspace{ID: 7}, StoreStaffID: 3}
	if code, _ := getSessions(t, h, store, "/aum/sessions"); code != http.StatusSeeOther {
		t.Errorf("a store login got %d", code)
	}
	req := httptest.NewRequest(http.MethodPost, "/aum/sessions", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), owner)))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST got %d", rec.Code)
	}
}
