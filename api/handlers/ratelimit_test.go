package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiter(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	l := NewRateLimiter(3, 15*time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if l.Allow("1.2.3.4") {
		t.Fatal("4th request in the window should be blocked")
	}
	if !l.Allow("5.6.7.8") {
		t.Fatal("other IPs must not be affected")
	}

	now = now.Add(16 * time.Minute)
	if !l.Allow("1.2.3.4") {
		t.Fatal("limit should reset after the window")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("POST", "/auth/start", nil)
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("X-Forwarded-For", "9.9.9.9")
	if got := clientIP(r); got != "10.0.0.1" {
		t.Fatalf("X-Forwarded-For must not be trusted, got %s", got)
	}
	r.Header.Set("Fly-Client-IP", "203.0.113.7")
	if got := clientIP(r); got != "203.0.113.7" {
		t.Fatalf("want Fly-Client-IP, got %s", got)
	}
}

type fakeRateStore struct {
	counts map[string]int
	keys   []string
	err    error
}

func (f *fakeRateStore) Hit(_ context.Context, key string, _ time.Duration) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.keys = append(f.keys, key)
	f.counts[key]++
	return f.counts[key], nil
}

// Two app machines share one store, so together they allow only Limit.
func TestRateLimiterSharedStore(t *testing.T) {
	store := &fakeRateStore{counts: map[string]int{}}
	a := NewRateLimiter(3, 15*time.Minute).WithStore(store, "signin")
	b := NewRateLimiter(3, 15*time.Minute).WithStore(store, "signin")

	for i, l := range []*RateLimiter{a, b, a} {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if b.Allow("1.2.3.4") || a.Allow("1.2.3.4") {
		t.Fatal("4th and later requests across machines should be blocked")
	}
	if !a.Allow("5.6.7.8") {
		t.Fatal("other IPs must not be affected")
	}
	if store.keys[0] != "signin:1.2.3.4" {
		t.Fatalf("store key = %q, want the limiter name as prefix", store.keys[0])
	}
}

// If the shared store fails, the limiter still limits on this machine.
func TestRateLimiterStoreFailureFallsBack(t *testing.T) {
	store := &fakeRateStore{counts: map[string]int{}, err: errors.New("db down")}
	l := NewRateLimiter(2, time.Minute).WithStore(store, "feedback")
	for i := 1; i <= 2; i++ {
		if !l.Allow("u1") {
			t.Fatalf("request %d should be allowed", i)
		}
	}
	if l.Allow("u1") {
		t.Fatal("local fallback should block the 3rd request")
	}
	var nilLimiter *RateLimiter
	if nilLimiter.WithStore(store, "x") != nil || !nilLimiter.Allow("k") {
		t.Fatal("a nil limiter allows everything")
	}
}
