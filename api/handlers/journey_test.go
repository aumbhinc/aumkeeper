package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/growth"
)

func TestJourneyEvents(t *testing.T) {
	type got struct {
		path string
		ev   growth.Event
	}
	var seen []got
	h := NewJourneyEvents(func(_ context.Context, path string, ev growth.Event) { seen = append(seen, got{path, ev}) })
	post := func(form url.Values, headers map[string]string) int {
		req := httptest.NewRequest(http.MethodPost, "/growth/event", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	ok := url.Values{"event": {"demo_completed"}, "path": {"sale-demo"}}
	for _, tc := range []struct {
		name    string
		form    url.Values
		headers map[string]string
		status  int
		counted int
	}{
		{"known event", ok, nil, http.StatusNoContent, 1},
		{"global privacy control", ok, map[string]string{"Sec-GPC": "1"}, http.StatusNoContent, 0},
		{"do not track", ok, map[string]string{"DNT": "1"}, http.StatusNoContent, 0},
		{"unknown event", url.Values{"event": {"purchase"}, "path": {"home"}}, nil, http.StatusBadRequest, 0},
		{"unknown path", url.Values{"event": {"landing_entry"}, "path": {"/for/x?email=a@b.c"}}, nil, http.StatusBadRequest, 0},
		{"extra fields are ignored", url.Values{"event": {"tool_completed"}, "path": {"tool-profit-margin"}, "cost": {"4.00"}, "email": {"a@b.c"}}, nil, http.StatusNoContent, 1},
	} {
		seen = nil
		if code := post(tc.form, tc.headers); code != tc.status || len(seen) != tc.counted {
			t.Errorf("%s: status %d, counted %d; want %d, %d", tc.name, code, len(seen), tc.status, tc.counted)
		}
	}
	if len(seen) != 1 || seen[0] != (got{"tool-profit-margin", growth.ToolCompleted}) {
		t.Errorf("recorded %+v", seen)
	}
}

func TestOnboardingNotesEntryOnlyWhenMeasured(t *testing.T) {
	// Declined is the single gate used by NoteEntry and the event endpoint.
	for header, want := range map[string]bool{"Sec-GPC": true, "DNT": true} {
		r := httptest.NewRequest(http.MethodPost, "/auth/start", nil)
		r.Header.Set(header, "1")
		if growth.Declined(r) != want {
			t.Errorf("%s not honored", header)
		}
	}
	if growth.Declined(httptest.NewRequest(http.MethodPost, "/auth/start", nil)) {
		t.Error("measurement declined without a signal")
	}
}

func TestGrowthViewJourneyByEntryPath(t *testing.T) {
	h := &AdminHandler{
		Growth: func(context.Context) ([3]int64, error) { return [3]int64{4, 2, 1}, nil },
		Journey: func(context.Context) ([]growth.PathRow, error) {
			return []growth.PathRow{
				{Path: "tool-profit-margin", Visits: 40, ToolsCompleted: 10, Workspaces: 4, FirstSales: 2, PlansActivated: 1},
				{Path: growth.Unknown, Workspaces: 3},
				{Path: "<script>", Visits: 1},
			}, nil
		},
	}
	w := httptest.NewRecorder()
	h.growth(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	body := w.Body.String()
	for _, want := range []string{
		"Conversion by entry path", "<td>tool-profit-margin</td><td>40</td><td>0</td><td>10</td><td>4</td><td>2 (50%)</td><td>1 (25%)</td>",
		"<td>unknown</td>", "&lt;script&gt;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("growth page missing %q", want)
		}
	}
	if strings.Contains(body, "<td><script>") {
		t.Error("entry path not escaped")
	}
	h.Journey = func(context.Context) ([]growth.PathRow, error) { return nil, context.DeadlineExceeded }
	w = httptest.NewRecorder()
	h.growth(w, httptest.NewRequest(http.MethodGet, "/admin/growth", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "can't be loaded") || !strings.Contains(w.Body.String(), "<dd>4</dd>") {
		t.Error("a failed entry-path report must not hide the milestone counts")
	}
}
