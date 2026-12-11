package handlers

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestBusinessPlanGenerator(t *testing.T) {
	for _, tc := range []struct {
		name, margin string
		status       int
		want         string
	}{
		{"projection", "50", 200, "<td>12</td><td>2000</td><td>500</td><td>7000</td>"},
		{"invalid", "101", 400, "role=\"alert\""},
		{"negative", "-1", 400, "role=\"alert\""},
		{"zero margin", "0", 200, "<dd>Not attainable at zero margin</dd>"},
		{"round up break even", "30", 200, "<dd>1667</dd>"},
		{"funding gap", "10", 200, "<dd>2600</dd>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{"idea": {"<script>alert(1)</script>"}, "capital": {"2000"}, "startup": {"1000"}, "revenue": {"2000"}, "fixed": {"500"}, "margin": {tc.margin}}
			req := httptest.NewRequest("POST", "/tools/business-plan-generator", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			BusinessPlanGenerator(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("unexpected response %d: %s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "<script>") {
				t.Fatal("unescaped input")
			}
			if tc.status == 200 && !strings.Contains(w.Body.String(), "action=\"/auth/start\"") {
				t.Fatal("missing signup CTA")
			}
		})
	}
}

func TestBusinessPlanGET(t *testing.T) {
	w := httptest.NewRecorder()
	BusinessPlanGenerator(w, httptest.NewRequest("GET", "/tools/business-plan-generator", nil))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected GET response")
	}
}
