package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// launchRepoSpy records which writes reached the repository.
type launchRepoSpy struct {
	calls []string
	steps []domain.LaunchStep
}

func (s *launchRepoSpy) Start(context.Context, int, int, time.Time, []repository.LaunchSeed) (domain.LaunchGuide, error) {
	s.calls = append(s.calls, "start")
	return domain.LaunchGuide{ID: 1}, nil
}
func (s *launchRepoSpy) Latest(context.Context, int) (domain.LaunchGuide, []domain.LaunchStep, error) {
	return domain.LaunchGuide{ID: 1}, s.steps, nil
}
func (s *launchRepoSpy) SetNotes(context.Context, int, int, int, string) error {
	s.calls = append(s.calls, "notes")
	return nil
}
func (s *launchRepoSpy) Reschedule(context.Context, int, int, time.Time) (int, error) {
	s.calls = append(s.calls, "resume")
	return 1, nil
}
func (s *launchRepoSpy) Review(context.Context, int, int, int, string, string, string, *repository.LaunchFollowUp) error {
	s.calls = append(s.calls, "review")
	return nil
}

type launchTaskSpy struct{ calls []string }

func (s *launchTaskSpy) ApplyAction(_ context.Context, _, _ int, action string) error {
	s.calls = append(s.calls, action)
	return nil
}

func launchPost(t *testing.T, h http.Handler, pattern, target string, acct domain.Account, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Pattern = pattern
	req.SetPathValue("day", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec
}

func TestLaunchRolesAndStoreSignIn(t *testing.T) {
	ws := &domain.Workspace{ID: 3}
	owner := domain.Account{User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleOwner}
	member := domain.Account{User: domain.User{ID: 2}, Workspace: ws, Role: domain.RoleMember}
	admin := domain.Account{User: domain.User{ID: 4}, Workspace: ws, Role: domain.RoleAdmin}
	store := domain.Account{User: domain.User{}, Workspace: ws, Role: domain.RoleMember, StoreStaffID: 5}

	spy := &launchRepoSpy{}
	far := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	for d := 1; d <= domain.LaunchDays; d++ {
		spy.steps = append(spy.steps, domain.LaunchStep{Day: d, TaskID: d, Status: domain.TaskTodo, Due: &far})
	}
	tasks := &launchTaskSpy{}
	h := NewLaunchHandler(nil, services.NewLaunchService(spy, tasks, time.UTC))

	// A member can read the guide but cannot change anything: every write
	// is refused with 403 and nothing reaches the repository.
	for _, c := range []struct{ pattern, target string }{
		{"POST /launch/start", "/launch/start"},
		{"POST /launch/resume", "/launch/resume"},
		{"POST /launch/days/{day}/notes", "/launch/days/1/notes"},
		{"POST /launch/days/{day}/action", "/launch/days/1/action"},
		{"POST /launch/review", "/launch/review"},
	} {
		rec := launchPost(t, h, c.pattern, c.target, member, url.Values{"outcome": {"x"}, "decision": {"stop"}, "notes": {"x"}, "action": {"done"}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("member %s: %d", c.pattern, rec.Code)
		}
	}
	if len(spy.calls) != 0 || len(tasks.calls) != 0 {
		t.Fatalf("a member's request changed something: %v %v", spy.calls, tasks.calls)
	}

	// An admin can keep notes, finish days and resume.
	launchPost(t, h, "POST /launch/days/{day}/notes", "/launch/days/1/notes", admin, url.Values{"notes": {"called three bakeries"}})
	launchPost(t, h, "POST /launch/days/{day}/action", "/launch/days/1/action", admin, url.Values{"action": {"done"}})
	if strings.Join(spy.calls, ",") != "notes" || len(tasks.calls) != 1 {
		t.Fatalf("admin calls: %v %v", spy.calls, tasks.calls)
	}

	// The owner starts the guide.
	rec := launchPost(t, h, "POST /launch/start", "/launch/start", owner, nil)
	if rec.Header().Get("Location") != "/launch?msg=started" || spy.calls[len(spy.calls)-1] != "start" {
		t.Fatalf("owner start: %q %v", rec.Header().Get("Location"), spy.calls)
	}

	// A PIN sign-in on a store device reaches nothing here.
	before := len(spy.calls)
	rec = launchPost(t, h, "POST /launch/start", "/launch/start", store, nil)
	if rec.Code != http.StatusForbidden || len(spy.calls) != before {
		t.Fatalf("store sign-in: %d %v", rec.Code, spy.calls)
	}
}

func TestLaunchReopenSubmittedDaySaysManagerMustApprove(t *testing.T) {
	ws := &domain.Workspace{ID: 3}
	admin := domain.Account{User: domain.User{ID: 4}, Workspace: ws, Role: domain.RoleAdmin}
	spy := &launchRepoSpy{}
	far := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	for d := 1; d <= domain.LaunchDays; d++ {
		st := domain.TaskTodo
		if d == 1 {
			st = domain.TaskSubmitted
		}
		spy.steps = append(spy.steps, domain.LaunchStep{Day: d, TaskID: d, Status: st, Due: &far})
	}
	tasks := &launchTaskSpy{}
	h := NewLaunchHandler(nil, services.NewLaunchService(spy, tasks, time.UTC))
	rec := launchPost(t, h, "POST /launch/days/{day}/action", "/launch/days/1/action", admin, url.Values{"action": {"reopen"}})
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=submitted") || strings.Contains(loc, "closedtask") {
		t.Fatalf("reopen submitted: %q", loc)
	}
	if len(tasks.calls) != 0 {
		t.Fatalf("task changed: %v", tasks.calls)
	}
}
