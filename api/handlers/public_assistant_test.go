package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

type stubVisitor struct{ calls int }

func (s *stubVisitor) AnswerVisitor(context.Context, string, string, []string) (json.RawMessage, error) {
	s.calls++
	return json.RawMessage(`{"answer":"Yes.","links":["/help"]}`), nil
}

func TestPublicAssistantLimits(t *testing.T) {
	m := &stubVisitor{}
	h := &PublicAssistantHandler{
		Visitor:   &assistant.Visitor{Model: m, Facts: "f", Pages: PublicPages()},
		PerMinute: NewRateLimiter(2, time.Minute),
		Sitewide:  NewRateLimiter(3, time.Hour),
	}
	ask := func(ip, body, ct string) int {
		req := httptest.NewRequest(http.MethodPost, "/assistant/ask", strings.NewReader(body))
		req.Header.Set("Content-Type", ct)
		req.RemoteAddr = ip + ":1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	q := `{"text":"can I use it on my phone?"}`
	if c := ask("10.0.0.1", q, "application/json"); c != 200 {
		t.Fatalf("first: %d", c)
	}
	ask("10.0.0.1", q, "application/json")
	if c := ask("10.0.0.1", q, "application/json"); c != http.StatusTooManyRequests {
		t.Fatalf("third from one visitor: %d", c)
	}
	if c := ask("10.0.0.2", q, "application/json"); c != 200 {
		t.Fatalf("another visitor: %d", c)
	}
	if c := ask("10.0.0.3", q, "application/json"); c != http.StatusServiceUnavailable {
		t.Fatalf("over the site-wide cap: %d", c)
	}
	if c := ask("10.0.0.4", `{"text":"x","workspace_id":1}`, "application/json"); c != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", c)
	}
	if c := ask("10.0.0.4", `text=x`, "application/x-www-form-urlencoded"); c != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d", c)
	}
	if m.calls != 3 {
		t.Fatalf("model calls = %d, want 3", m.calls)
	}
}

func TestPublicFactsComeFromThePages(t *testing.T) {
	facts := PublicFacts("help@example.test")
	for _, want := range []string{"Zelle", "/features/orders", "/for/convenience-stores", "help@example.test", "Profit margin calculator"} {
		if !strings.Contains(facts, want) {
			t.Fatalf("facts missing %q", want)
		}
	}
	if domain.EarlyAccess && !strings.Contains(facts, "free during early access") {
		t.Fatal("facts don't say it is free during early access")
	}
	pages := PublicPages()
	for _, p := range []string{"/help", "/#pricing", "/features/staff", "/for/liquor-stores"} {
		if pages[p] == "" {
			t.Fatalf("no label for %s", p)
		}
	}
}
