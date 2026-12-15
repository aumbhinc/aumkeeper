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
)

// supportSpy records which calls reached the repository.
type supportSpy struct {
	calls []string
	err   error
}

func (s *supportSpy) note(c string) { s.calls = append(s.calls, c) }

func (s *supportSpy) Open(_ context.Context, ws, user int, in repository.SupportOpen) (int, error) {
	s.note("open")
	return 7, s.err
}
func (s *supportSpy) Link(_ context.Context, ws, customerID, orderID int) (int, string, int, error) {
	if customerID == 0 && orderID == 0 {
		return 0, "", 0, repository.ErrSupportInvalid
	}
	if orderID > 0 {
		return 5, "Ana Lee", 12, nil
	}
	return customerID, "Ana Lee", 0, nil
}
func (s *supportSpy) Get(_ context.Context, ws, id int) (domain.SupportCase, []domain.SupportEvent, error) {
	due := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	return domain.SupportCase{ID: id, WorkspaceID: ws, CustomerID: 5, CustomerName: "Ana Lee", OrderID: 9, OrderNumber: 12,
			Kind: domain.SupportWarranty, Subject: "Grinder stopped", Status: domain.SupportOpen, Due: &due, CreatedAt: time.Now()},
		[]domain.SupportEvent{{Kind: "opened", Body: "Grinder stopped", ActorName: "Sam", CreatedAt: time.Now()},
			{Kind: "note", Body: "Customer was upset on the phone", ActorName: "Sam", CreatedAt: time.Now()}}, nil
}
func (s *supportSpy) List(context.Context, int, repository.SupportFilter) ([]domain.SupportCase, error) {
	return []domain.SupportCase{{ID: 7, CustomerID: 5, CustomerName: "Ana Lee", Kind: domain.SupportComplaint, Subject: "Late order", Status: domain.SupportWaiting, CreatedAt: time.Now()}}, nil
}
func (s *supportSpy) People(context.Context, int) ([]domain.SupportPerson, error) {
	return []domain.SupportPerson{{UserID: 1, Name: "Owner"}}, nil
}
func (s *supportSpy) AddNote(context.Context, int, int, int, string) error {
	s.note("note")
	return s.err
}
func (s *supportSpy) Assign(context.Context, int, int, int, int, *time.Time) error {
	s.note("assign")
	return s.err
}
func (s *supportSpy) SetWaiting(context.Context, int, int, int, bool) error {
	s.note("status")
	return s.err
}
func (s *supportSpy) Resolve(context.Context, int, int, int, string) error {
	s.note("resolve")
	return s.err
}
func (s *supportSpy) Reopen(context.Context, int, int, int, string) error {
	s.note("reopen")
	return s.err
}

func supportServe(h http.Handler, method, pattern, target string, acct domain.Account, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Pattern = pattern
	req.SetPathValue("id", "7")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec
}

func TestSupportRoles(t *testing.T) {
	ws := &domain.Workspace{ID: 3}
	owner := domain.Account{User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleOwner}
	admin := domain.Account{User: domain.User{ID: 4}, Workspace: ws, Role: domain.RoleAdmin}
	member := domain.Account{User: domain.User{ID: 2}, Workspace: ws, Role: domain.RoleMember}
	store := domain.Account{Workspace: ws, Role: domain.RoleMember, StoreStaffID: 5}
	spy := &supportSpy{}
	h := NewSupportHandler(nil, spy)

	managerOnly := []struct{ pattern, target string }{
		{"POST /support/{id}/assign", "/support/7/assign"},
		{"POST /support/{id}/status", "/support/7/status"},
		{"POST /support/{id}/resolve", "/support/7/resolve"},
		{"POST /support/{id}/reopen", "/support/7/reopen"},
	}
	form := url.Values{"assignee": {"1"}, "status": {"waiting"}, "resolution": {"done"}, "reason": {"x"}}
	// A member cannot assign, resolve or reopen: 403 and nothing reaches the repository.
	for _, c := range managerOnly {
		if rec := supportServe(h, "POST", c.pattern, c.target, member, form); rec.Code != http.StatusForbidden {
			t.Errorf("member %s: %d", c.pattern, rec.Code)
		}
	}
	// A PIN sign-in on a store device reaches nothing, not even to read.
	for _, c := range append(managerOnly,
		struct{ pattern, target string }{"POST /support", "/support"},
		struct{ pattern, target string }{"POST /support/{id}/notes", "/support/7/notes"},
		struct{ pattern, target string }{"GET /support", "/support"},
		struct{ pattern, target string }{"GET /support/{id}", "/support/7"}) {
		method := strings.Split(c.pattern, " ")[0]
		if rec := supportServe(h, method, c.pattern, c.target, store, form); rec.Code != http.StatusForbidden {
			t.Errorf("store %s: %d", c.pattern, rec.Code)
		}
	}
	if len(spy.calls) != 0 {
		t.Fatalf("a refused request reached the repository: %v", spy.calls)
	}

	// A member may open a case and add a note.
	rec := supportServe(h, "POST", "POST /support", "/support", member, url.Values{"customer": {"5"}, "kind": {"complaint"}, "subject": {"Late"}})
	if rec.Header().Get("Location") != "/support/7?msg=opened" {
		t.Fatalf("member open: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = supportServe(h, "POST", "POST /support/{id}/notes", "/support/7/notes", member, url.Values{"body": {"called back"}})
	if rec.Header().Get("Location") != "/support/7?msg=note" {
		t.Fatalf("member note: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// Owners and admins can do the rest.
	for _, acct := range []domain.Account{owner, admin} {
		for _, c := range managerOnly {
			if rec := supportServe(h, "POST", c.pattern, c.target, acct, form); rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "err=") {
				t.Errorf("%s %s: %d %q", acct.Role, c.pattern, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
	if got := strings.Join(spy.calls, ","); got != "open,note,assign,status,resolve,reopen,assign,status,resolve,reopen" {
		t.Fatalf("calls: %s", got)
	}

	// The repository's own refusal shows as a message, not an error page.
	spy.err = repository.ErrSupportForbidden
	rec = supportServe(h, "POST", "POST /support/{id}/notes", "/support/7/notes", member, url.Values{"body": {"x"}})
	if rec.Header().Get("Location") != "/support/7?err=forbidden" {
		t.Fatalf("repo refusal: %q", rec.Header().Get("Location"))
	}
	// A bad status or due date never reaches the repository.
	spy.err, spy.calls = nil, nil
	supportServe(h, "POST", "POST /support/{id}/status", "/support/7/status", owner, url.Values{"status": {"resolved"}})
	supportServe(h, "POST", "POST /support/{id}/assign", "/support/7/assign", owner, url.Values{"assignee": {"1"}, "due": {"tomorrow"}})
	if len(spy.calls) != 0 {
		t.Fatalf("invalid input reached the repository: %v", spy.calls)
	}
}

func TestSupportPagesRender(t *testing.T) {
	ws := &domain.Workspace{ID: 3}
	owner := domain.Account{User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleOwner}
	member := domain.Account{User: domain.User{ID: 2}, Workspace: ws, Role: domain.RoleMember}
	h := NewSupportHandler(featureRenderer(t), &supportSpy{})

	rec := supportServe(h, "GET", "GET /support", "/support?show=all&customer=5", member, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Late order") || !strings.Contains(rec.Body.String(), "Waiting on customer") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	rec = supportServe(h, "GET", "GET /support/new", "/support/new?order=9", member, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ORD-0012") || !strings.Contains(rec.Body.String(), `name="order" value="9"`) {
		t.Fatalf("new from sale: %d %s", rec.Code, rec.Body.String())
	}
	rec = supportServe(h, "GET", "GET /support/new", "/support/new", member, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("new with nothing to link: %d", rec.Code)
	}

	// A member sees the history and notes, but not the manager forms.
	rec = supportServe(h, "GET", "GET /support/{id}", "/support/7", member, nil)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "Customer was upset on the phone") || !strings.Contains(body, "/support/7/notes") ||
		strings.Contains(body, "/support/7/resolve") || strings.Contains(body, "/support/7/assign") {
		t.Fatalf("member detail: %d %s", rec.Code, body)
	}
	// An owner can assign and resolve.
	rec = supportServe(h, "GET", "GET /support/{id}", "/support/7", owner, nil)
	body = rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "/support/7/resolve") || !strings.Contains(body, "/support/7/assign") || !strings.Contains(body, "does not issue a refund") {
		t.Fatalf("owner detail: %d %s", rec.Code, body)
	}
}
