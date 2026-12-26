package aispend

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/domain"
)

// A person who leaves while the model is working still counts against every
// cap; a request that never left counts for nothing (#1431).
func TestMiddlewareCountsCancelledCalls(t *testing.T) {
	pool, wss := spendPool(t, "aispend_cancel")
	var calls atomic.Int64
	// leave is the caller's cancel: the provider has the whole request when
	// it is called, and never answers.
	var leave context.CancelFunc
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body) // or the server never sees the client leave
		leave()
		<-r.Context().Done()
	}))
	defer srv.Close()

	business := WithWorkspace(context.Background(), wss[0])
	// Each call's worst case is a little over 500 millicents (1,000 tokens
	// out at 500c/MTok), so a cap of 1 cent holds one call and not two.
	for _, tc := range []struct {
		name             string
		ctx              context.Context
		business, public int64
		platform         int64
		wantPlatform     bool
		wantMsg          string
	}{
		{"business", business, 1, 100, 100, false, msgBusiness},
		{"public", context.Background(), 100, 1, 100, false, msgPublic},
		{"platform", business, 100, 100, 1, true, msgPlatform},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), `DELETE FROM ai_spend_events`); err != nil {
				t.Fatal(err)
			}
			g := guardFor(pool)
			g.Config.Prices = Prices{"claude-test": {InCentsPerMTok: 100, OutCentsPerMTok: 500}}
			g.Config.PlanMonthlyCents[domain.TierIntelligent] = tc.business
			g.Config.PublicDailyCents = tc.public
			g.Config.PlatformDailyCents = tc.platform
			ask := func(ctx context.Context, opts ...option.RequestOption) error {
				opts = append([]option.RequestOption{option.WithBaseURL(srv.URL), option.WithAPIKey("test"),
					option.WithMaxRetries(0), g.Option()}, opts...)
				client := anthropic.NewClient(opts...)
				_, err := client.Messages.New(ctx, anthropic.MessageNewParams{Model: "claude-test", MaxTokens: 1000,
					Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hello"))}})
				return err
			}
			last := func() (status string, cost, reserved int64) {
				if err := pool.QueryRow(context.Background(), `SELECT status, COALESCE(cost_millicents, 0), reserved_millicents
					FROM ai_spend_events ORDER BY id DESC LIMIT 1`).Scan(&status, &cost, &reserved); err != nil {
					t.Fatal(err)
				}
				return
			}

			// Cancelled before it is sent: a middleware inside the guard's
			// cancels, so the transport never gets a connection.
			before, cancelBefore := context.WithCancel(tc.ctx)
			defer cancelBefore()
			sentSoFar := calls.Load()
			if err := ask(before, option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
				cancelBefore()
				return next(req)
			})); err == nil {
				t.Fatal("a cancelled call succeeded")
			}
			if calls.Load() != sentSoFar {
				t.Fatal("the call reached the provider")
			}
			if status, _, _ := last(); status != "released" {
				t.Errorf("cancelled before sending: %s, want released", status)
			}

			// Cancelled after the provider has it: counted at the worst case.
			during, cancelDuring := context.WithCancel(tc.ctx)
			defer cancelDuring()
			leave = cancelDuring
			if err := ask(during); err == nil {
				t.Fatal("a cancelled call succeeded")
			}
			if calls.Load() != sentSoFar+1 {
				t.Fatal("the call did not reach the provider")
			}
			if status, cost, reserved := last(); status != "settled" || cost != reserved || cost <= 500 {
				t.Errorf("cancelled after sending: %s cost=%d reserved=%d", status, cost, reserved)
			}

			// It takes up the cap: the next call is refused, not sent.
			le, ok := IsLimit(ask(tc.ctx))
			if !ok || le.Platform != tc.wantPlatform || le.Message != tc.wantMsg {
				t.Errorf("after a cancelled call: %v", le)
			}
			if calls.Load() != sentSoFar+1 {
				t.Error("a refused call reached the provider")
			}
		})
	}
}
