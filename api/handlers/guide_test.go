package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

type guideStub struct{ calls int }

func (g *guideStub) Guide(_ context.Context, q string, draft bool) (string, error) {
	g.calls++
	return q, nil
}
func TestGuideBudgetAndInput(t *testing.T) {
	g := new(guideStub)
	h := GuideHandler(g, NewRateLimiter(1, time.Hour))
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"question":"test","workspace":4}`, 400}, {`{"question":"test"}{}`, 400}, {`{"question":"test"}`, 200}, {`{"question":"more"}`, 429},
	} {
		req := httptest.NewRequest("POST", "/assistant/guide", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != tc.status {
			t.Errorf("got %d want %d", rec.Code, tc.status)
		}
	}
	if g.calls != 1 {
		t.Fatal(g.calls)
	}
}
func TestGuideDocuments(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	r := featureRenderer(t)
	for _, page := range []string{"home", "dashboard", "addproduct"} {
		rec := httptest.NewRecorder()
		r.OK(rec, page, &render.RenderData{Account: render.AccountBar{Email: "test@example.org", WorkspaceName: "Sample"}, Dashboard: render.DashboardView{CanManage: true, SalesToday: "$42"}})
		if strings.Count(rec.Body.String(), "ask-aum.js") != 1 || !strings.Contains(rec.Body.String(), `data-ai="false"`) {
			t.Errorf("%s missing local guide, status %d", page, rec.Code)
		}
		if page == "dashboard" && !strings.Contains(rec.Body.String(), "/assistant/practice/") {
			t.Error("missing practice link")
		}
		if !strings.Contains(rec.Body.String(), `data-endpoint=""`) {
			t.Errorf("%s: without a key Aum must use local help", page)
		}
	}
}

// With a key, Aum asks the command router in a workspace, the website
// helper on public pages, and nothing for store logins (#604).
func TestAumEndpoints(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("PUBLIC_ASSISTANT", "")
	t.Setenv("AUM_GUIDE", "")
	r := featureRenderer(t)
	for _, tc := range []struct {
		name    string
		account render.AccountBar
		want    string
	}{
		{"workspace", render.AccountBar{Email: "o@example.org", WorkspaceName: "Shop"}, `data-mode="workspace" data-ai="true" data-endpoint="/assistant/command"`},
		// A workspace on Free offers no drafting (#761); the 402 stays the fallback.
		{"workspace on Free", render.AccountBar{Email: "o@example.org", WorkspaceName: "Shop", NoAum: true}, `data-mode="workspace" data-ai="false"`},
		// Drafting needs a signed-in workspace (#761): never on public pages.
		{"public", render.AccountBar{}, `data-mode="public" data-ai="false" data-endpoint="/assistant/ask"`},
		{"signed in, no workspace yet", render.AccountBar{Email: "o@example.org"}, `data-ai="false"`},
		{"store login", render.AccountBar{Email: "s@example.org", WorkspaceName: "Shop", Store: true}, `data-ai="false" data-endpoint=""`},
	} {
		rec := httptest.NewRecorder()
		r.OK(rec, "home", &render.RenderData{Account: tc.account})
		if body := rec.Body.String(); strings.Count(body, "ask-aum.js") != 1 || !strings.Contains(body, tc.want) {
			t.Errorf("%s: want %s", tc.name, tc.want)
		}
	}
	t.Setenv("PUBLIC_ASSISTANT", "off")
	rec := httptest.NewRecorder()
	r.OK(rec, "home", &render.RenderData{})
	if !strings.Contains(rec.Body.String(), `data-mode="public" data-ai="false" data-endpoint=""`) {
		t.Error("PUBLIC_ASSISTANT=off should keep public questions local")
	}
}

// One business using up the daily budget must not turn another away (#547).
func TestGuideBudgetIsPerWorkspace(t *testing.T) {
	g := new(guideStub)
	h := GuideHandler(g, NewRateLimiter(1, time.Hour))
	ask := func(wsID int) int {
		req := httptest.NewRequest("POST", "/assistant/guide", strings.NewReader(`{"question":"test"}`))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(WithAccount(req.Context(), domain.Account{Workspace: &domain.Workspace{ID: wsID}}))
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code
	}
	if c := ask(1); c != 200 {
		t.Fatalf("first ask from A: %d", c)
	}
	if c := ask(1); c != 429 {
		t.Fatalf("A's second ask should hit its budget, got %d", c)
	}
	if c := ask(2); c != 200 {
		t.Fatalf("B must not share A's budget, got %d", c)
	}
}
