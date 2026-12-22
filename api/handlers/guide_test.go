package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

type guideStub struct {
	mu    sync.Mutex
	calls int
}

func (g *guideStub) Guide(_ context.Context, q string, draft bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	return q, nil
}
func TestGuideBudgetAndInput(t *testing.T) {
	g := new(guideStub)
	h := GuideHandler(g, NewRateLimiter(1, time.Hour), nil)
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

// Ask Aum keeps its conversation in the tab under the page's storage scope
// (#904): one person in one business, empty on public pages, and escaped.
func TestAumScope(t *testing.T) {
	r := featureRenderer(t)
	for _, tc := range []struct {
		name    string
		account render.AccountBar
		want    string
	}{
		{"workspace", render.AccountBar{Email: "o@example.org", WorkspaceName: "Shop", Scope: "w12u34"}, `data-scope="w12u34"`},
		{"public", render.AccountBar{}, `data-scope=""`},
		{"escaped", render.AccountBar{Email: "o@example.org", WorkspaceName: "Shop", Scope: `"><b`}, `data-scope="&#34;&gt;&lt;b"`},
		// A store device (staff PIN sessions) keeps no conversation.
		{"store", render.AccountBar{Email: "", WorkspaceName: "Shop", Store: true, Scope: "w12s5"}, `data-scope=""`},
	} {
		rec := httptest.NewRecorder()
		r.OK(rec, "home", &render.RenderData{Account: tc.account})
		if body := rec.Body.String(); !strings.Contains(body, tc.want) {
			t.Errorf("%s: want %s", tc.name, tc.want)
		}
	}
}

// Staff who sign in with their PIN on a store device have no user id, so a
// scope built from it ("w12u0") would be shared by every staff member on
// that device. Each gets their own (#904, #547).
func TestAccountBarScopeIsPerStaffOnStoreDevices(t *testing.T) {
	ws := &domain.Workspace{ID: 12}
	a := accountBar(domain.Account{Workspace: ws, StoreStaffID: 5, User: domain.User{FullName: "A"}})
	b := accountBar(domain.Account{Workspace: ws, StoreStaffID: 6, User: domain.User{FullName: "B"}})
	if a.Scope != "w12s5" || b.Scope != "w12s6" {
		t.Fatalf("store staff scopes = %q, %q; want w12s5, w12s6", a.Scope, b.Scope)
	}
	if o := accountBar(domain.Account{Workspace: ws, User: domain.User{ID: 34, Email: "o@example.org"}}); o.Scope != "w12u34" {
		t.Fatalf("owner scope = %q, want w12u34", o.Scope)
	}
}

func guideAsk(h http.HandlerFunc, wsID int) int {
	req := httptest.NewRequest("POST", "/assistant/guide", strings.NewReader(`{"question":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(WithAccount(req.Context(), domain.Account{Workspace: &domain.Workspace{ID: wsID}}))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Code
}

// One business using up its share must not turn another away, and the
// service-wide budget stays the ceiling however many businesses ask (#547).
func TestGuideBudgetIsPerWorkspaceInsideTheSharedBudget(t *testing.T) {
	g := new(guideStub)
	shared := NewRateLimiter(3, time.Hour)
	h := GuideHandler(g, shared, NewRateLimiter(2, time.Hour))
	for i, want := range []int{200, 200, 429} {
		if c := guideAsk(h, 1); c != want {
			t.Fatalf("A ask %d: got %d want %d", i+1, c, want)
		}
	}
	// A's refused call did not use the shared count: B still gets the third.
	if c := guideAsk(h, 2); c != 200 {
		t.Fatalf("B must not be blocked by A, got %d", c)
	}
	// The shared budget (3) is now spent: a third business is refused.
	if c := guideAsk(h, 3); c != 429 {
		t.Fatalf("service-wide budget must cap the total, got %d", c)
	}
	if g.calls != 3 {
		t.Fatalf("model calls = %d, want 3", g.calls)
	}
}

func TestGuideBusinessLimitIsTheDocumentedOne(t *testing.T) {
	if GuideBusinessDailyLimit != 100 {
		t.Fatalf("business limit = %d", GuideBusinessDailyLimit)
	}
}

// Many calls at once from one business: exactly its limit get through, and
// the shared count is used only by those.
func TestGuideLimitsHoldUnderConcurrency(t *testing.T) {
	g := &guideStub{}
	h := GuideHandler(g, NewRateLimiter(50, time.Hour), NewRateLimiter(7, time.Hour))
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if guideAsk(h, 1) == 200 {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 7 {
		t.Fatalf("allowed %d, want 7", ok.Load())
	}
	// The shared budget had 50; 33 refused calls did not take any of it.
	for i := 0; i < 43; i++ {
		if c := guideAsk(h, 2+i); c != 200 {
			t.Fatalf("other business %d refused (%d): refused calls used the shared count", i, c)
		}
	}
}

// ctxGuide records the workspace context each Guide call received.
type ctxGuide struct {
	got []assistant.WorkspaceContext
	ok  []bool
}

func (g *ctxGuide) Guide(ctx context.Context, _ string, _ bool) (string, error) {
	wc, ok := assistant.WorkspaceContextFrom(ctx)
	g.got, g.ok = append(g.got, wc), append(g.ok, ok)
	return "ok", nil
}

func guideAskAs(h http.HandlerFunc, body string, acct *domain.Account) int {
	req := httptest.NewRequest("POST", "/assistant/guide", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if acct != nil {
		req = req.WithContext(WithAccount(req.Context(), *acct))
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Code
}

// Signed-in questions are answered for the session's workspace; signed-out
// and store-device requests get none, and the body cannot pick a workspace (#900).
func TestGuideRoutesToTheSessionWorkspace(t *testing.T) {
	g := new(ctxGuide)
	h := GuideHandler(g, NewRateLimiter(50, time.Hour), nil)
	a := &domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 1, Name: "Shop A", Industry: "retail"}}
	b := &domain.Account{Role: domain.RoleMember, Workspace: &domain.Workspace{ID: 2, Name: "Shop B"}}
	store := &domain.Account{StoreStaffID: 9, Role: domain.RoleMember, Workspace: &domain.Workspace{ID: 1, Name: "Shop A"}}
	q := `{"question":"test"}`

	for _, c := range []int{guideAskAs(h, q, a), guideAskAs(h, q, b), guideAskAs(h, q, nil), guideAskAs(h, q, store)} {
		if c != 200 {
			t.Fatalf("status %d", c)
		}
	}
	if len(g.got) != 4 {
		t.Fatalf("model calls = %d", len(g.got))
	}
	if !g.ok[0] || g.got[0].WorkspaceID != 1 || g.got[0].Name != "Shop A" || g.got[0].Role != domain.RoleOwner {
		t.Errorf("signed-in A got %+v ok=%v", g.got[0], g.ok[0])
	}
	if !g.ok[1] || g.got[1].WorkspaceID != 2 || g.got[1].Name != "Shop B" || g.got[1].Industry != "" {
		t.Errorf("other workspace B got %+v ok=%v: must see only its own", g.got[1], g.ok[1])
	}
	if g.ok[2] {
		t.Errorf("signed-out got workspace context %+v", g.got[2])
	}
	if g.ok[3] {
		t.Errorf("store device got workspace context %+v", g.got[3])
	}

	// A body that names a workspace is refused and reaches no model.
	if c := guideAskAs(h, `{"question":"test","workspace":2}`, a); c != 400 {
		t.Errorf("body workspace: got %d want 400", c)
	}
	if len(g.got) != 4 {
		t.Errorf("refused request reached the model")
	}
}
