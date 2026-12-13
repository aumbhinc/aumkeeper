package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	t.Setenv("ENABLE_AUM_GUIDE", "")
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
	}
}
