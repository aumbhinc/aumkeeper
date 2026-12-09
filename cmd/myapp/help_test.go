package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// /help is public, lists the questions, and shows the support email and
// reply-time promise only when they are configured.
func TestHelpPage(t *testing.T) {
	get := func() string {
		t.Helper()
		mux := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/help", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/help: %d", rec.Code)
		}
		return rec.Body.String()
	}
	t.Setenv("SUPPORT_EMAIL", "")
	t.Setenv("SALES_EMAIL", "")
	t.Setenv("SUPPORT_REPLY_TIME", "")
	body := get()
	if !strings.Contains(body, "How do I sign in?") || strings.Contains(body, "Email support") {
		t.Error("without an inbox the page should answer questions but show no contact card")
	}

	t.Setenv("SUPPORT_EMAIL", "help@aumkeeper.test")
	t.Setenv("SUPPORT_REPLY_TIME", "one business day")
	body = get()
	for _, want := range []string{"mailto:help@aumkeeper.test", "We reply within one business day.", `id="pay-in-person"`, `href="/billing"`} {
		if !strings.Contains(body, want) {
			t.Errorf("help page missing %q", want)
		}
	}
}

func TestReleaseNotesFromAppNavigation(t *testing.T) {
	router := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	for _, path := range []string{"/dashboard", "/customers"} {
		if !strings.Contains(get(path), `href="/help#whats-new"`) {
			t.Errorf("%s menu is missing the release notes link", path)
		}
	}
	help := get("/help")
	if !strings.Contains(help, `id="whats-new"`) || !strings.Contains(help, `<time datetime="`) {
		t.Error("Help should render dated release notes at the linked section")
	}
}
