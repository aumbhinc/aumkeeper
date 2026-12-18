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
	wait    int // RetryAfter seconds the person is asked to wait
	// after is the stand-in's retry-after header; empty means it sends
	// retry-after-ms: 1 instead.
	after string
}

var fallbackCases = []fallbackCase{
	// A missing or wrong key in production never reaches here: with no
	// ANTHROPIC_API_KEY the routes are not registered (cmd/myapp/main.go
	// assistantOn, api.PublicAssistantEnabled) and the page shows local
	// help (render.aumSetup). A key the provider rejects is a setup problem,
	// not an outage: no retry, and the operator is alerted (#958).
	{name: "rejected key", status: http.StatusUnauthorized, errType: "authentication_error", calls: 1, msg: msgNotConfigured, retry: false},
	{name: "key without permission", status: http.StatusForbidden, errType: "permission_error", calls: 1, msg: msgNotConfigured, retry: false},
	// The stand-in sends retry-after-ms: 1, which is raised to the 5 s floor.
	{name: "rate limited", status: http.StatusTooManyRequests, errType: "rate_limit_error", calls: 2, msg: busyMessage(busyMinWait), retry: true, wait: 5},
	{name: "provider error", status: http.StatusInternalServerError, errType: "api_error", calls: 2, msg: msgUnavailable, retry: true},
	{name: "overloaded", status: 529, errType: "overloaded_error", calls: 2, msg: busyMessage(busyMinWait), retry: true, wait: 5},
	// A wait that ends after the call's deadline is not slept through by
	// the SDK (that would end as "took too long"): one request, and the
	// person is told the provider's own wait (#959).
	{name: "rate limited, long wait", status: http.StatusTooManyRequests, errType: "rate_limit_error", after: "30", calls: 1, msg: busyMessage(30 * time.Second), retry: true, wait: 30},
	{name: "overloaded, long wait", status: 529, errType: "overloaded_error", after: "45", calls: 1, msg: busyMessage(45 * time.Second), retry: true, wait: 45},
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
		if c.after != "" {
			w.Header().Set("retry-after", c.after)
		} else {
			w.Header().Set("retry-after-ms", "1")
		}
		w.WriteHeader(c.status)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"` + c.errType + `","message":"provider detail that must not reach the person"}}`))
	}))
	t.Cleanup(srv.Close)
	client := anthropic.NewClient(append([]option.RequestOption{
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test-key"),
	}, retryOptions()...)...) // as NewClaude sets them
	return &Claude{client: client, model: DefaultModel}, &calls
}

func TestSignedInAskAumFallback(t *testing.T) {
	for _, c := range fallbackCases {
		t.Run(c.name, func(t *testing.T) {
			model, calls := standInAPI(t, c)
			rt := &Router{Model: model, Timeout: 200 * time.Millisecond, Location: time.UTC}
			got := rt.Route(context.Background(), Actor{WorkspaceID: 1, UserID: 1, Role: domain.RoleOwner}, Command{Text: "sold 2 rice"})
			if got.Kind != KindError || got.Message != c.msg || got.Retry != c.retry || got.RetryAfter != c.wait {
				t.Fatalf("got %+v, want error %q retry=%v wait=%d", got, c.msg, c.retry, c.wait)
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
			if got.Kind != KindError || got.Message != c.msg || got.Retry != c.retry || got.RetryAfter != c.wait {
				t.Fatalf("got %+v, want error %q retry=%v wait=%d", got, c.msg, c.retry, c.wait)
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

func TestRetryAfterBounds(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		h    map[string]string
		want time.Duration
	}{
		{"none", nil, busyDefaultWait},
		{"ms below floor", map[string]string{"retry-after-ms": "1"}, busyMinWait},
		{"ms rounded up", map[string]string{"retry-after-ms": "12300"}, 13 * time.Second},
		{"seconds", map[string]string{"retry-after": "30"}, 30 * time.Second},
		{"seconds above cap", map[string]string{"retry-after": "3600"}, busyMaxWait},
		{"http date", map[string]string{"retry-after": now.Add(42 * time.Second).Format(http.TimeFormat)}, 42 * time.Second},
		{"ms wins over seconds", map[string]string{"retry-after-ms": "8000", "retry-after": "50"}, 8 * time.Second},
		{"garbage", map[string]string{"retry-after": "soon"}, busyDefaultWait},
	}
	for _, c := range cases {
		h := http.Header{}
		for k, v := range c.h {
			h.Set(k, v)
		}
		if got := retryAfter(h, now); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// TestBusyWithoutDeadlineStillRetries checks noRetryPastDeadline only
// steps in when there is a deadline to protect: a call without one keeps
// the SDK's single retry.
func TestBusyWithoutDeadlineStillRetries(t *testing.T) {
	model, calls := standInAPI(t, fallbackCase{status: http.StatusTooManyRequests, errType: "rate_limit_error", after: "0"})
	_, err := model.Interpret(context.Background(), Input{Command: "sold 2 rice", Today: "2026-12-17"})
	if !providerBusy(err) {
		t.Fatalf("err = %v, want a busy provider error", err)
	}
	if n := atomic.LoadInt64(calls); n != 2 {
		t.Fatalf("API calls = %d, want 2", n)
	}
}
