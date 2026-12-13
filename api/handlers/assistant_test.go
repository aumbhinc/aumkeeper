package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

type stubInterpreter struct {
	answer string
	calls  int
}

func (s *stubInterpreter) Interpret(context.Context, assistant.Input) (json.RawMessage, error) {
	s.calls++
	return json.RawMessage(s.answer), nil
}

type stubCatalog struct{ reads []int }

func (c *stubCatalog) ListProducts(_ context.Context, ws int) ([]domain.Product, error) {
	c.reads = append(c.reads, ws)
	if ws != 7 {
		return nil, nil
	}
	return []domain.Product{{ID: 5, WorkspaceID: 7, Name: "Green Tea", Status: domain.ProductStatusActive}}, nil
}

const teaSale = `{"intent":"record_sale","question":"","sale":{"lines":[{"product":"green tea","quantity":2}],"customer":"","payment":"cash"},"invoice":{"supplier":"","lines":[]},"period":""}`
const profitToday = `{"intent":"gross_profit","question":"","sale":{"lines":[],"customer":"","payment":""},"invoice":{"supplier":"","lines":[]},"period":"today"}`

func assistantAccount(ws int, role string) domain.Account {
	return domain.Account{User: domain.User{ID: 1}, Workspace: &domain.Workspace{ID: ws}, Role: role}
}

func postCommand(t *testing.T, h http.Handler, acct *domain.Account, contentType, body string) (*httptest.ResponseRecorder, assistant.Result) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/assistant/command", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if acct != nil {
		req = req.WithContext(WithAccount(req.Context(), *acct))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var res assistant.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("response is not JSON: %q", rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	return rec, res
}

func TestAssistantUsesTheSessionsBusiness(t *testing.T) {
	model := &stubInterpreter{answer: teaSale}
	cat := &stubCatalog{}
	h := NewAssistantHandler(&assistant.Router{Model: model, Catalog: cat})
	member := assistantAccount(7, domain.RoleMember)

	rec, res := postCommand(t, h, &member, "application/json", `{"text":"sell 2 green tea for cash"}`)
	if rec.Code != http.StatusOK || res.Kind != assistant.KindSaleDraft {
		t.Fatalf("%d %+v", rec.Code, res)
	}
	if res.Sale.Lines[0].ProductID != 5 || res.Sale.Lines[0].Quantity != 2 {
		t.Fatalf("draft = %+v", res.Sale)
	}

	// The body cannot pick another business.
	rec, _ = postCommand(t, h, &member, "application/json", `{"text":"sell tea","workspace_id":8}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown body field: %d", rec.Code)
	}
	for _, ws := range cat.reads {
		if ws != 7 {
			t.Fatalf("read workspace %d", ws)
		}
	}
}

func TestAssistantRefusals(t *testing.T) {
	model := &stubInterpreter{answer: profitToday}
	h := NewAssistantHandler(&assistant.Router{Model: model, Catalog: &stubCatalog{}})
	member := assistantAccount(7, domain.RoleMember)
	owner := assistantAccount(7, domain.RoleOwner)
	store := owner
	store.StoreStaffID = 3
	noWorkspace := domain.Account{User: domain.User{ID: 1}, Role: domain.RoleOwner}

	for _, tc := range []struct {
		name        string
		acct        *domain.Account
		contentType string
		body        string
		want        int
	}{
		{"signed out", nil, "application/json", `{"text":"profit?"}`, http.StatusForbidden},
		{"no workspace", &noWorkspace, "application/json", `{"text":"profit?"}`, http.StatusForbidden},
		{"store PIN device", &store, "application/json", `{"text":"profit?"}`, http.StatusForbidden},
		{"form post", &owner, "application/x-www-form-urlencoded", `text=profit`, http.StatusUnsupportedMediaType},
		{"broken json", &owner, "application/json", `{"text":`, http.StatusBadRequest},
		{"two objects", &owner, "application/json", `{"text":"a"}{"text":"b"}`, http.StatusBadRequest},
		{"member asks profit", &member, "application/json", `{"text":"profit today?"}`, http.StatusForbidden},
		{"owner asks profit", &owner, "application/json; charset=utf-8", `{"text":"profit today?"}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, res := postCommand(t, h, tc.acct, tc.contentType, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status %d (%+v), want %d", rec.Code, res, tc.want)
			}
			if tc.want == http.StatusForbidden && res.Profit != nil {
				t.Fatalf("denied response carries a query: %+v", res)
			}
		})
	}

	req := httptest.NewRequest(http.MethodGet, "/assistant/command", nil)
	req = req.WithContext(WithAccount(req.Context(), owner))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestDashboardShowsCommandBar(t *testing.T) {
	r := featureRenderer(t)
	for _, tc := range []struct {
		name                string
		on, manage          bool
		wantBar, wantProfit bool
	}{
		{"off", false, true, false, false},
		{"owner", true, true, true, true},
		{"member", true, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.OK(rec, "dashboard", &render.RenderData{Dashboard: render.DashboardView{Assistant: tc.on, CanManage: tc.manage}})
			body := rec.Body.String()
			if got := strings.Contains(body, `data-endpoint="/assistant/command"`); got != tc.wantBar {
				t.Fatalf("bar present = %v, want %v", got, tc.wantBar)
			}
			if got := strings.Contains(body, `data-example="What was my gross profit today?"`); got != tc.wantProfit {
				t.Fatalf("profit example = %v, want %v", got, tc.wantProfit)
			}
			if tc.wantBar {
				for _, want := range []string{`<label class="ak-label" for="ak-ask-text">`, `class="ak-btn ak-mic" aria-pressed="false" hidden`, `/static/js/assistant.js`, `aria-live="polite"`} {
					if !strings.Contains(body, want) {
						t.Fatalf("bar is missing %s", want)
					}
				}
			}
		})
	}
}
