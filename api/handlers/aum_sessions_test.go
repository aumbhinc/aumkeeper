package handlers

import (
	"context"
	"errors"
	"fmt"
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
	trail     []aum.Event
	actErr    error
	acted     string
}

func (f *fakeSessions) Trail(_ context.Context, a aum.Actor, id int64) ([]aum.Event, error) {
	if _, ok := f.objs[id]; !ok {
		return nil, aum.ErrNotFound
	}
	return f.trail, nil
}

func (f *fakeSessions) Cancel(_ context.Context, a aum.Actor, id int64) (aum.Objective, []aum.Task, error) {
	f.gotActor, f.acted = a, fmt.Sprintf("cancel %d", id)
	return aum.Objective{}, nil, f.actErr
}

func (f *fakeSessions) Decide(_ context.Context, a aum.Actor, id int64, ref string, approve bool) (aum.Task, error) {
	f.gotActor, f.acted = a, fmt.Sprintf("decide %d %s %v", id, ref, approve)
	return aum.Task{}, f.actErr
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
		trail: []aum.Event{
			{Event: "created", CreatedAt: at},
			{Event: "awaiting_approval", TaskRef: "ok", CreatedAt: at},
		},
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
		`data-session-live data-id="1"`,
		`action="/aum/sessions/1/steps/ok/approve"`,
		`action="/aum/sessions/1/steps/ok/reject"`,
		`action="/aum/sessions/1/cancel"`,
		`Session started`,
		`Waiting for approval · ok`,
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
	req := httptest.NewRequest(http.MethodPut, "/aum/sessions", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), owner)))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT got %d", rec.Code)
	}
}

// The buttons on an open session (#951) act through the engine as the
// signed-in person and come back to the session; a refusal changes nothing.
func TestAumSessionActions(t *testing.T) {
	f := &fakeSessions{}
	h := sessionsPage(t, f)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /aum/sessions/{id}/cancel", h.ServeAction)
	mux.HandleFunc("POST /aum/sessions/{id}/steps/{ref}/{decision}", h.ServeAction)
	owner := domain.Account{User: domain.User{ID: 5}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	post := func(acct domain.Account, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
		return rec
	}
	for path, want := range map[string]struct{ acted, to string }{
		"/aum/sessions/4/cancel":               {"cancel 4", "/aum/sessions?done=cancelled&open=4"},
		"/aum/sessions/4/steps/ok/approve":     {"decide 4 ok true", "/aum/sessions?done=approved&open=4"},
		"/aum/sessions/4/steps/publish/reject": {"decide 4 publish false", "/aum/sessions?done=rejected&open=4"},
	} {
		f.acted = ""
		rec := post(owner, path)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want.to || f.acted != want.acted {
			t.Errorf("%s: %d %q, engine did %q", path, rec.Code, rec.Header().Get("Location"), f.acted)
		}
		if f.gotActor != (aum.Actor{WorkspaceID: 7, UserID: 5, Role: domain.RoleOwner}) {
			t.Errorf("%s: actor %+v", path, f.gotActor)
		}
	}
	for path, code := range map[string]int{
		"/aum/sessions/x/cancel":         http.StatusNotFound,
		"/aum/sessions/4/steps/ok/maybe": http.StatusNotFound,
	} {
		f.acted = ""
		if rec := post(owner, path); rec.Code != code || f.acted != "" {
			t.Errorf("%s: %d, engine did %q", path, rec.Code, f.acted)
		}
	}
	for err, code := range map[error]int{
		aum.ErrNotFound:    http.StatusNotFound,
		aum.ErrDenied:      http.StatusNotFound,
		aum.ErrNotAwaiting: http.StatusConflict,
		errors.New("db"):   http.StatusServiceUnavailable,
	} {
		f.actErr = err
		if rec := post(owner, "/aum/sessions/4/steps/ok/approve"); rec.Code != code {
			t.Errorf("%v: got %d, want %d", err, rec.Code, code)
		}
	}
	f.actErr = nil
	store := domain.Account{User: domain.User{ID: 8}, Workspace: &domain.Workspace{ID: 7}, StoreStaffID: 3}
	f.acted = ""
	if rec := post(store, "/aum/sessions/4/cancel"); rec.Code != http.StatusForbidden || f.acted != "" {
		t.Errorf("store login: %d, engine did %q", rec.Code, f.acted)
	}
}

func TestSessionSignatureMatchesScript(t *testing.T) {
	got := SessionSignature("running", []aum.Task{{Ref: "b", Status: "pending"}, {Ref: "a", Status: "succeeded"}})
	if want := "running;a=succeeded,b=pending"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Starting a session from plain words (#969): the words and the form's key
// reach the planner as typed, success opens the new session, and a job Aum
// cannot do keeps the words and starts nothing.
func TestAumSessionStart(t *testing.T) {
	f := &fakeSessions{}
	h := sessionsPage(t, f)
	owner := domain.Account{User: domain.User{ID: 5}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	var gotKey, gotJob string
	var gotActor aum.Actor
	var answer error
	h.Start = func(_ context.Context, a aum.Actor, key, job string) (aum.Objective, error) {
		gotActor, gotKey, gotJob = a, key, job
		if answer != nil {
			return aum.Objective{}, answer
		}
		return aum.Objective{ID: 42}, nil
	}
	_, body := getSessions(t, h, owner, "/aum/sessions")
	if !strings.Contains(body, `action="/aum/sessions"`) || !strings.Contains(body, `name="key" value="session-`) {
		t.Fatal("the page should offer the new-session form with a key")
	}
	start := func(job string) *httptest.ResponseRecorder {
		t.Helper()
		form := "key=session-abc123456789&job=" + strings.ReplaceAll(job, " ", "+")
		req := httptest.NewRequest(http.MethodPost, "/aum/sessions", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeStart(rec, req.WithContext(WithAccount(req.Context(), owner)))
		return rec
	}
	rec := start("Review my inventory and prepare a replenishment plan")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/aum/sessions?open=42&done=started" {
		t.Errorf("start: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if gotKey != "session-abc123456789" || gotJob != "Review my inventory and prepare a replenishment plan" ||
		gotActor != (aum.Actor{WorkspaceID: 7, UserID: 5, Role: domain.RoleOwner}) {
		t.Errorf("planner got %q %q %+v", gotKey, gotJob, gotActor)
	}
	answer = &aum.PlanError{Message: "Aum can't do that job yet."}
	rec = start("Improve my business website")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Aum can&#39;t do that job yet.") ||
		!strings.Contains(rec.Body.String(), ">Improve my business website</textarea>") {
		t.Errorf("unsupported job: %d", rec.Code)
	}
	for err, code := range map[error]int{
		aum.ErrDenied:          http.StatusForbidden,
		aum.ErrNoPlanner:       http.StatusServiceUnavailable,
		errors.New("provider"): http.StatusServiceUnavailable,
		aum.ErrBadKey:          http.StatusBadRequest,
		aum.ErrKeyReused:       http.StatusSeeOther,
	} {
		answer = err
		if rec := start("Review stock"); rec.Code != code {
			t.Errorf("%v: got %d, want %d", err, rec.Code, code)
		}
	}
	h.Start = nil
	if _, body := getSessions(t, h, owner, "/aum/sessions"); strings.Contains(body, `name="job"`) {
		t.Error("no planner, so no new-session form")
	}
}
