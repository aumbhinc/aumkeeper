package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"aumkeeper/internal/aispend"
)

type healthReports struct {
	mu   sync.Mutex
	keys []string
	text []string
}

func (f *healthReports) Report(key, summary, detail string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, key)
	f.text = append(f.text, summary+"\n"+detail)
}

func (f *healthReports) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.keys {
		if k == key {
			n++
		}
	}
	return n
}

type healthClock struct{ t time.Time }

func (c *healthClock) now() time.Time { return c.t }

func newHealth(r *healthReports) (*ProviderHealth, *healthClock) {
	clk := &healthClock{t: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)}
	return NewProviderHealth(r, 3, 10*time.Minute, clk.now), clk
}

func statusErr(code int) error { return &anthropic.Error{StatusCode: code} }

func TestProviderHealthAuthFailureAlerts(t *testing.T) {
	for _, code := range []int{401, 403} {
		r := &healthReports{}
		h, _ := newHealth(r)
		h.Record(statusErr(code))
		h.Record(statusErr(code)) // same window: still one alert
		if got := r.count(providerAuthKey); got != 1 {
			t.Errorf("HTTP %d: %d auth alerts, want 1", code, got)
		}
	}
}

func TestProviderHealthThresholdAlertsOncePerWindow(t *testing.T) {
	r := &healthReports{}
	h, clk := newHealth(r)
	for i := 0; i < 2; i++ {
		h.Record(statusErr(529))
	}
	if r.count(providerErrorsKey) != 0 {
		t.Fatal("alerted below the threshold")
	}
	for i := 0; i < 6; i++ {
		h.Record(statusErr(500))
		clk.t = clk.t.Add(time.Second)
	}
	if got := r.count(providerErrorsKey); got != 1 {
		t.Fatalf("%d alerts in one window, want 1", got)
	}
	clk.t = clk.t.Add(11 * time.Minute)
	for i := 0; i < 3; i++ {
		h.Record(fmt.Errorf("dial: %w", errors.New("connection refused")))
	}
	if got := r.count(providerErrorsKey); got != 2 {
		t.Fatalf("%d alerts over two windows, want 2", got)
	}
}

func TestProviderHealthHealthyAndIrrelevantErrorsSendNothing(t *testing.T) {
	r := &healthReports{}
	h, _ := newHealth(r)
	for i := 0; i < 10; i++ {
		h.Record(nil)
		h.Record(context.Canceled)
		h.Record(statusErr(400))
		h.Record(statusErr(404))
		// Our own spending cap (#905) is not a provider failure.
		h.Record(fmt.Errorf("POST /v1/messages: %w", &aispend.LimitError{Message: "over this month's AI allowance"}))
	}
	if len(r.keys) != 0 {
		t.Fatalf("alerts for a healthy provider: %v", r.keys)
	}
}

func TestProviderHealthAlertsCarryOnlyStatus(t *testing.T) {
	r := &healthReports{}
	h, _ := newHealth(r)
	h.Record(statusErr(401))
	for i := 0; i < 3; i++ {
		h.Record(errors.New("sk-ant-secret customer asked about invoice 42"))
	}
	for _, s := range r.text {
		for _, bad := range []string{"sk-ant", "invoice", "customer asked"} {
			if contains(s, bad) {
				t.Errorf("alert leaks %q: %s", bad, s)
			}
		}
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestProviderHealthNilIsNoOp(t *testing.T) {
	var nilHealth *ProviderHealth
	nilHealth.Record(statusErr(401))
	if h := NewProviderHealth(nil, 3, time.Minute, nil); h != nil {
		t.Fatal("a nil reporter should give a nil, inert recorder")
	}
	SetProviderHealth(nil)
	err := statusErr(500)
	if got := noteProviderError(err); got != err {
		t.Fatal("noteProviderError must return the error unchanged")
	}
}
