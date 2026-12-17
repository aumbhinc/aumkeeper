package assistant

// Ask Aum when an AI spending cap refuses the call (#906, D02-08). In the
// app the cap's own message reaches the person, never the raw error, and
// Try again only shows when waiting can help. The public website helper
// answers from the store's facts instead.

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/domain"
)

// cappedModel is a real client whose spending guard refuses every call,
// as aispend.Guard's middleware does, so no request reaches the provider.
func cappedModel(le *aispend.LimitError, calls *int64) *Claude {
	refuse := func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		atomic.AddInt64(calls, 1)
		return nil, le
	}
	client := anthropic.NewClient(append([]option.RequestOption{
		option.WithBaseURL("http://127.0.0.1:1"), // never dialled
		option.WithAPIKey("test-key"),
		option.WithMiddleware(refuse),
	}, retryOptions()...)...)
	return &Claude{client: client, model: DefaultModel}
}

func TestAskAumSpendCapStates(t *testing.T) {
	cases := []struct {
		name string
		le   aispend.LimitError
	}{
		{"business cap reached", aispend.LimitError{Message: "This business has used its AI allowance for this month."}},
		{"platform pause", aispend.LimitError{Message: "Aum is paused for a moment.", Platform: true}},
		{"allowance unknown", aispend.LimitError{Message: "Aum couldn't check the allowance. Try again in a moment.", Retry: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			check := func(who string, got Result, calls int64) {
				t.Helper()
				if got.Kind != KindError || got.Message != c.le.Message || got.Retry != c.le.Retry || got.RetryAfter != 0 {
					t.Fatalf("%s: got %+v, want error %q retry=%v", who, got, c.le.Message, c.le.Retry)
				}
				if strings.Contains(got.Message, "aispend") || got.Message == msgUnavailable {
					t.Fatalf("%s: raw or generic message shown: %q", who, got.Message)
				}
				if got.Sale != nil || got.Invoice != nil || got.Profit != nil {
					t.Fatalf("%s: a refused call must not carry a draft: %+v", who, got)
				}
				if calls < 1 {
					t.Fatalf("%s: the guard was never asked", who)
				}
			}
			le := c.le
			var calls int64
			rt := &Router{Model: cappedModel(&le, &calls), Timeout: 3 * time.Second, Location: time.UTC}
			got := rt.Route(context.Background(), Actor{WorkspaceID: 1, UserID: 1, Role: domain.RoleOwner}, Command{Text: "sold 2 rice"})
			check("signed in", got, atomic.LoadInt64(&calls))

			calls = 0
			v := &Visitor{Model: cappedModel(&le, &calls), Facts: "FACTS", Timeout: 3 * time.Second}
			pub := v.Ask(context.Background(), "are you open today?")
			if pub.Kind == KindError || pub.Message == "" || strings.Contains(pub.Message, "aispend") || pub.Message == c.le.Message {
				t.Fatalf("public: want the facts-only answer, got %+v", pub)
			}
		})
	}
}
