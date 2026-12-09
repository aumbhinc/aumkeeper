package httpsec

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var ok = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

func TestHeadersDefaults(t *testing.T) {
	h := Headers(ok, HeaderOptions{HSTS: true})

	req := httptest.NewRequest(http.MethodGet, "http://app.test/dashboard", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	want := map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"X-Frame-Options":            "DENY",
		"Referrer-Policy":            "strict-origin-when-cross-origin",
		"Cross-Origin-Opener-Policy": "same-origin",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, d := range []string{"frame-ancestors 'none'", "object-src 'none'", "base-uri 'self'", "form-action 'self'"} {
		if !strings.Contains(csp, d) {
			t.Errorf("CSP missing %q: %s", d, csp)
		}
	}
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS on plain HTTP: %q", got)
	}

	// Behind Fly's proxy the request arrives as HTTP with X-Forwarded-Proto.
	req.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Strict-Transport-Security"); !strings.HasPrefix(got, "max-age=") {
		t.Errorf("HSTS over HTTPS = %q", got)
	}

	// Off in development.
	rec = httptest.NewRecorder()
	Headers(ok, HeaderOptions{}).ServeHTTP(rec, req)
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS with HSTS off: %q", got)
	}
}

func TestHeadersHandlerCanOverride(t *testing.T) {
	strict := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Referrer-Policy", "no-referrer")
	})
	rec := httptest.NewRecorder()
	Headers(strict, HeaderOptions{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
		t.Errorf("CSP override lost: %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy override lost: %q", got)
	}
}

func TestSameOrigin(t *testing.T) {
	exempt := func(r *http.Request) bool { return r.URL.Path == "/stripe/webhook" }
	h := SameOrigin(ok, exempt)

	cases := []struct {
		name, method, path string
		headers            map[string]string
		want               int
	}{
		{"GET from another site", "GET", "/dashboard", map[string]string{"Sec-Fetch-Site": "cross-site"}, 200},
		{"same-origin form post", "POST", "/customers", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://app.test"}, 200},
		{"user typed or bookmarked", "POST", "/customers", map[string]string{"Sec-Fetch-Site": "none"}, 200},
		{"cross-site post", "POST", "/customers", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.test"}, 403},
		{"same-site subdomain post", "POST", "/customers", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://shop.app.test"}, 403},
		{"cross-site delete", "DELETE", "/customers/1", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"cross-site cart add", "POST", "/shop/acme/cart", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"old browser, matching Origin", "POST", "/customers", map[string]string{"Origin": "https://app.test"}, 200},
		{"old browser, other Origin", "POST", "/customers", map[string]string{"Origin": "https://evil.test"}, 403},
		{"old browser, Origin null", "POST", "/customers", map[string]string{"Origin": "null"}, 403},
		{"Sec-Fetch-Site wins over spoofable Origin", "POST", "/customers", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://app.test"}, 403},
		{"not a browser", "POST", "/customers", nil, 200},
		{"Stripe webhook is exempt", "POST", "/stripe/webhook", map[string]string{"Sec-Fetch-Site": "cross-site"}, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "https://app.test"+c.path, nil)
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("got %d, want %d", rec.Code, c.want)
			}
		})
	}
}

type countLimiter struct {
	limit int
	seen  map[string]int
}

func (c *countLimiter) Allow(key string) bool {
	c.seen[key]++
	return c.seen[key] <= c.limit
}

func TestRateLimit(t *testing.T) {
	l := &countLimiter{limit: 2, seen: map[string]int{}}
	h := RateLimit(l, time.Minute, ok)

	get := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/shop/acme", nil)
		req.Header.Set("Fly-Client-IP", ip)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for i := 0; i < 2; i++ {
		if rec := get("1.1.1.1"); rec.Code != 200 {
			t.Fatalf("request %d: %d", i+1, rec.Code)
		}
	}
	rec := get("1.1.1.1")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over limit: %d", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Errorf("Retry-After = %q", got)
	}
	if rec := get("2.2.2.2"); rec.Code != 200 {
		t.Errorf("other visitor blocked: %d", rec.Code)
	}
	// A nil limiter allows everything.
	rec = httptest.NewRecorder()
	RateLimit(nil, time.Minute, ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 {
		t.Errorf("nil limiter: %d", rec.Code)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", "6.6.6.6")
	if got := ClientIP(req); got != "10.0.0.1" {
		t.Errorf("without Fly header: %q", got)
	}
	req.Header.Set("Fly-Client-IP", " 9.9.9.9 ")
	if got := ClientIP(req); got != "9.9.9.9" {
		t.Errorf("with Fly header: %q", got)
	}
}
