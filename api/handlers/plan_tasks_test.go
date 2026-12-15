package handlers

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func postHandoff(form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/plan-tasks/handoff", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	PlanHandoffHandler().ServeHTTP(w, req)
	return w
}

func TestPlanHandoff(t *testing.T) {
	w := postHandoff(url.Values{"stage": {"launching"}, "idea": {"  Test   cafe "}, "key": {"costs", "setup"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PlanTasksPath {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].MaxAge != planHandoffMaxAge {
		t.Fatalf("cookies %+v", cookies)
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookies[0].Value)
	if err != nil || strings.ContainsAny(string(raw), "0123456789") {
		t.Errorf("the cookie should hold no numbers: %q %v", raw, err)
	}
	req := httptest.NewRequest("GET", "/plan-tasks", nil)
	req.AddCookie(cookies[0])
	ph, ok := planHandoffFromCookie(req)
	if !ok || ph.Idea != "Test cafe" || ph.Stage != StageLaunching || len(ph.Keys) != 2 {
		t.Errorf("round trip: %+v %v", ph, ok)
	}

	long := strings.Repeat("x", 201)
	for name, form := range map[string]url.Values{
		"no idea":        {"stage": {"idea"}, "key": {"demand"}},
		"long idea":      {"stage": {"idea"}, "idea": {long}, "key": {"demand"}},
		"no checks":      {"stage": {"idea"}, "idea": {"A"}},
		"four checks":    {"stage": {"launching"}, "idea": {"A"}, "key": {"costs", "setup", "demand", "pricing"}},
		"unknown check":  {"stage": {"idea"}, "idea": {"A"}, "key": {"payroll"}},
		"wrong stage":    {"stage": {"existing"}, "idea": {"A"}, "key": {"setup"}},
		"unknown stage":  {"stage": {"retired"}, "idea": {"A"}, "key": {"demand"}},
		"repeated check": {"stage": {"idea"}, "idea": {"A"}, "key": {"demand", "demand"}},
	} {
		if w := postHandoff(form); w.Code != http.StatusBadRequest || len(w.Result().Cookies()) != 0 {
			t.Errorf("%s: %d, %d cookies", name, w.Code, len(w.Result().Cookies()))
		}
	}
	// An empty stage means idea.
	if w := postHandoff(url.Values{"idea": {"A"}, "key": {"demand"}}); w.Code != http.StatusSeeOther {
		t.Errorf("empty stage: %d", w.Code)
	}
	// A cookie that was edited by hand is ignored.
	req = httptest.NewRequest("GET", "/plan-tasks", nil)
	req.AddCookie(&http.Cookie{Name: PlanHandoffCookie, Value: base64.RawURLEncoding.EncodeToString([]byte(`{"s":"idea","i":"A","k":["demand","nope"]}`))})
	if _, ok := planHandoffFromCookie(req); ok {
		t.Error("a cookie with an unknown check was accepted")
	}
}

func TestAfterSignIn(t *testing.T) {
	plain := httptest.NewRequest("POST", "/auth/verify", nil)
	if got := afterSignIn(plain, "/dashboard", "owner"); got != "/dashboard" {
		t.Errorf("no plan: %q", got)
	}
	w := postHandoff(url.Values{"stage": {"idea"}, "idea": {"A"}, "key": {"demand"}})
	withPlan := httptest.NewRequest("POST", "/auth/verify", nil)
	withPlan.AddCookie(w.Result().Cookies()[0])
	if got := afterSignIn(withPlan, "/dashboard", "owner"); got != PlanTasksPath {
		t.Errorf("waiting plan: %q", got)
	}
	// Admins and members go to their usual page, not to a page they cannot use.
	for _, role := range []string{"admin", "member", ""} {
		if got := afterSignIn(withPlan, "/dashboard", role); got != "/dashboard" {
			t.Errorf("role %q: %q", role, got)
		}
	}
	// Someone who still has to set up their workspace goes there first.
	if got := afterSignIn(withPlan, "/onboarding", "owner"); got != "/onboarding" {
		t.Errorf("no workspace yet: %q", got)
	}
}
