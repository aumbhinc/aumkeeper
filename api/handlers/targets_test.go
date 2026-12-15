package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type targetRepoSpy struct{ calls []string }

func (s *targetRepoSpy) Save(context.Context, int, int, repository.TargetInput) (domain.Target, error) {
	s.calls = append(s.calls, "save")
	return domain.Target{ID: 1}, nil
}
func (s *targetRepoSpy) Approve(context.Context, int, int, int) error {
	s.calls = append(s.calls, "approve")
	return nil
}
func (s *targetRepoSpy) Revise(context.Context, int, int, int, int64, *int64, string) error {
	s.calls = append(s.calls, "revise")
	return nil
}
func (s *targetRepoSpy) List(context.Context, int) ([]domain.Target, error) { return nil, nil }

func targetPost(h http.Handler, pattern, target string, acct domain.Account, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Pattern = pattern
	req.SetPathValue("id", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
	return rec
}

func TestTargetsMemberCannotSetOrRead(t *testing.T) {
	ws := &domain.Workspace{ID: 3}
	owner := domain.Account{User: domain.User{ID: 1}, Workspace: ws, Role: domain.RoleOwner}
	admin := domain.Account{User: domain.User{ID: 4}, Workspace: ws, Role: domain.RoleAdmin}
	member := domain.Account{User: domain.User{ID: 2}, Workspace: ws, Role: domain.RoleMember}
	store := domain.Account{Workspace: ws, Role: domain.RoleMember, StoreStaffID: 5}

	spy := &targetRepoSpy{}
	h := NewTargetsHandler(nil, services.NewTargetService(spy, nil, nil))
	form := url.Values{"measure": {"sales"}, "target": {"1000"}, "from": {"2026-12-01"}, "to": {"2026-12-31"}, "reason": {"why"}}
	cases := []struct{ pattern, target string }{
		{"POST /targets", "/targets"},
		{"POST /targets/{id}/approve", "/targets/1/approve"},
		{"POST /targets/{id}/revise", "/targets/1/revise"},
		{"GET /targets", "/targets"},
	}
	for _, acct := range []domain.Account{member, store} {
		for _, c := range cases {
			method := http.MethodPost
			if strings.HasPrefix(c.pattern, "GET") {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, c.target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Pattern = c.pattern
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: %d", acct.Role, c.pattern, rec.Code)
			}
		}
	}
	if len(spy.calls) != 0 {
		t.Fatalf("a member's request reached the repository: %v", spy.calls)
	}

	for _, acct := range []domain.Account{owner, admin} {
		for _, c := range cases[:3] {
			rec := targetPost(h, c.pattern, c.target, acct, form)
			if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "err=") {
				t.Errorf("%s %s: %d %q", acct.Role, c.pattern, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
	if strings.Join(spy.calls, ",") != "save,approve,revise,save,approve,revise" {
		t.Fatalf("calls: %v", spy.calls)
	}
}
