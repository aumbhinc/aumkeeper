package assistant

// Fallback behaviour of Ask Aum when the model cannot answer (#899, D02-01).
// Each case runs the real Claude client against a stand-in API server, so
// the SDK's own retry and error handling is part of what is checked.

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/domain"
)

type fallbackCase struct {
	name    string
	status  int    // HTTP status the stand-in API returns
	errType string // Anthropic error type in the body
	hang    bool   // never answer; the caller's deadline must end it
	calls   int64  // requests the SDK should make (1 = no retry)
	msg     string // message the person sees
	retry   bool
}

var fallbackCases = []fallbackCase{
	// A missing or wrong key in production never reaches here: with no
	// ANTHROPIC_API_KEY the routes are not registered (cmd/myapp/main.go
	// assistantOn, api.PublicAssistantEnabled) and the page shows local
	// help (render.aumSetup). A key the provider rejects is a setup problem,
	// not an outage: no retry, and the operator is alerted (#958).
	{name: "rejected key", status: http.StatusUnauthorized, errType: "authentication_error", calls: 1, msg: msgNotConfigured, retry: false},
	{name: "key without permission", status: http.StatusForbidden, errType: "permission_error", calls: 1, msg: msgNotConfigured, retry: false},
	{name: "rate limited", status: http.StatusTooManyRequests, errType: "rate_limit_error", calls: 2, msg: msgUnavailable, retry: true},
	{name: "provider error", status: http.StatusInternalServerError, errType: "api_error", calls: 2, msg: msgUnavailable, retry: true},
	{name: "overloaded", status: 529, errType: "overloaded_error", calls: 2, msg: msgUnavailable, retry: true},
	{name: "timeout", hang: true, calls: 1, msg: msgTimeout, retry: true},
}

func standInAPI(t *testing.T, c fallbackCase) (*Claude, *int64) {
	t.Helper()
	var calls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		if c.hang {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("retry-after-ms", "1")
		w.WriteHeader(c.status)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"` + c.errType + `","message":"provider detail that must not reach the person"}}`))
	}))
	t.Cleanup(srv.Close)
	client := anthropic.NewClient(
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test-key"),
		option.WithMaxRetries(1), // as NewClaude sets it
	)
	return &Claude{client: client, model: DefaultModel}, &calls
}

func TestSignedInAskAumFallback(t *testing.T) {
	for _, c := range fallbackCases {
		t.Run(c.name, func(t *testing.T) {
			model, calls := standInAPI(t, c)
			rt := &Router{Model: model, Timeout: 200 * time.Millisecond, Location: time.UTC}
			got := rt.Route(context.Background(), Actor{WorkspaceID: 1, UserID: 1, Role: domain.RoleOwner}, Command{Text: "sold 2 rice"})
			if got.Kind != KindError || got.Message != c.msg || got.Retry != c.retry {
				t.Fatalf("got %+v, want error %q retry=%v", got, c.msg, c.retry)
			}
			if got.Sale != nil || got.Invoice != nil || got.Profit != nil {
				t.Fatalf("a failed call must not carry a draft: %+v", got)
			}
			if n := atomic.LoadInt64(calls); n != c.calls {
				t.Fatalf("API calls = %d, want %d", n, c.calls)
			}
		})
	}
}

func TestPublicAskAumFallback(t *testing.T) {
	for _, c := range fallbackCases {
		t.Run(c.name, func(t *testing.T) {
			model, calls := standInAPI(t, c)
			v := &Visitor{Model: model, Facts: "FACTS", Pages: map[string]string{"/help": "Help"}, Timeout: 200 * time.Millisecond}
			got := v.Ask(context.Background(), "can I record Zelle payments?")
			if got.Kind != KindError || got.Message != c.msg || got.Retry != c.retry {
				t.Fatalf("got %+v, want error %q retry=%v", got, c.msg, c.retry)
			}
			if n := atomic.LoadInt64(calls); n != c.calls {
				t.Fatalf("API calls = %d, want %d", n, c.calls)
			}
		})
	}
}

// TestRejectedKeyAlertsOperator checks the one log line an alert watches
// for (#958): it is marked, and carries neither the key nor the words.
func TestRejectedKeyAlertsOperator(t *testing.T) {
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

	c := fallbackCases[0]
	model, _ := standInAPI(t, c)
	rt := &Router{Model: model, Timeout: 200 * time.Millisecond, Location: time.UTC}
	rt.Route(context.Background(), Actor{WorkspaceID: 7, UserID: 1, Role: domain.RoleOwner}, Command{Text: "sold 2 rice"})
	v := &Visitor{Model: model, Facts: "FACTS", Timeout: 200 * time.Millisecond}
	v.Ask(context.Background(), "can I record Zelle payments?")

	out := buf.String()
	if n := strings.Count(out, rejectedKeyAlert); n != 2 {
		t.Fatalf("alert lines = %d, want 2 (one per call):\n%s", n, out)
	}
	for _, secret := range []string{"test-key", "sold 2 rice", "Zelle"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log contains %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "workspace 7") {
		t.Fatalf("signed-in alert should name the workspace:\n%s", out)
	}
}
