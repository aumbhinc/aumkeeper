package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// waitingGuide fails like the real client: with fail after d, or with the
// context's error if that ends first.
type waitingGuide struct {
	d    time.Duration
	fail error
}

func (g waitingGuide) Guide(ctx context.Context, _ string, _ bool) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(g.d):
		return "", g.fail
	}
}

// Only a model that ran out of time answers 504, so the page can say Aum was
// slow instead of asking for more words (#1659). The clock is synctest's, so
// the real 15-second limit is tested without waiting for it.
func TestGuideSaysWhenTheModelWasTooSlow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		model  waitingGuide
		leaves time.Duration // the client goes away after this long
		status int
		took   time.Duration
	}{
		{"slower than the limit", waitingGuide{d: time.Minute}, 0, http.StatusGatewayTimeout, 15 * time.Second},
		{"quick provider error", waitingGuide{d: time.Second, fail: errors.New("overloaded")}, 0, http.StatusServiceUnavailable, time.Second},
		// The provider's own timeout inside our limit is a provider error.
		{"provider timed out early", waitingGuide{d: time.Second, fail: context.DeadlineExceeded}, 0, http.StatusServiceUnavailable, time.Second},
		{"client went away", waitingGuide{d: time.Minute}, 2 * time.Second, http.StatusServiceUnavailable, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.leaves > 0 {
					time.AfterFunc(tc.leaves, cancel)
				}
				req := httptest.NewRequest("POST", "/assistant/guide", strings.NewReader(`{"question":"Field: Note.","draft":true}`)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				start := time.Now()
				GuideHandler(tc.model, NewRateLimiter(10, time.Hour), nil)(rec, req)
				if rec.Code != tc.status {
					t.Errorf("status %d, want %d", rec.Code, tc.status)
				}
				if took := time.Since(start); took != tc.took {
					t.Errorf("answered after %s, want %s", took, tc.took)
				}
			})
		})
	}
}
