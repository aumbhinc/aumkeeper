package handlers

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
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

// An in-progress target shows how far it is ahead of or behind even
// progress, on the targets page and on the executive view (#465). A
// settled target shows no pace.
func TestTargetPaceIsShown(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	target := domain.Target{ID: 7, Measure: domain.TargetSales, TargetCents: 100000, PeriodStart: d(1), PeriodEnd: d(31)}
	behind := services.MeasureTarget(target, domain.ExecutiveSummary{Sales: 200, Orders: 2}, d(10))
	ahead := services.MeasureTarget(target, domain.ExecutiveSummary{Sales: 400, Orders: 3}, d(10))
	reached := services.MeasureTarget(target, domain.ExecutiveSummary{Sales: 1000, Orders: 5}, d(10))
	rows := targetRows([]domain.TargetProgress{behind, ahead, reached})
	if r := rows[0]; !r.HasPace || r.AheadOfPace || r.Pace != 322.58 || r.PaceGap != 122.58 {
		t.Errorf("behind row: %+v", r)
	}
	if r := rows[1]; !r.HasPace || !r.AheadOfPace || r.PaceGap != 77.42 {
		t.Errorf("ahead row: %+v", r)
	}
	if rows[2].HasPace {
		t.Errorf("a reached target shows a pace: %+v", rows[2])
	}

	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	for _, page := range []struct {
		name string
		data *render.RenderData
	}{
		{"targets", &render.RenderData{Page: "targets", Targets: render.TargetsView{Rows: rows}}},
		{"executive", &render.RenderData{Page: "executive", Executive: render.ExecutiveView{Targets: rows}}},
	} {
		var out strings.Builder
		if err := tpl.ExecuteTemplate(&out, page.name, page.data); err != nil {
			t.Fatalf("%s: %v", page.name, err)
		}
		text := stripTags(out.String())
		for _, want := range []string{"$122.58 behind pace", "$77.42 ahead of pace"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s page lacks %q", page.name, want)
			}
		}
		if n := strings.Count(text, " pace"); n != 2 {
			t.Errorf("%s page shows a pace %d times, want 2 (none on the reached target)", page.name, n)
		}
	}
}

var tagPattern = regexp.MustCompile(`<[^>]+>`)

func stripTags(s string) string { return tagPattern.ReplaceAllString(s, "") }
