package handlers

import (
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
