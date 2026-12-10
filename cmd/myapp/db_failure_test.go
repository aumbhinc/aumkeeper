package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
)

// Failure drill (#190): the app is running in database mode and Postgres
// goes away. Pages must answer quickly with a clear "unavailable" response,
// must not look like the user was signed out, and must not leak internals.
// No real database is needed: the pool points at a port with nothing on it,
// or at a listener that accepts and never speaks.

func deadPool(t *testing.T, addr string) *pgxpool.Pool {
	t.Helper()
	cfg, err := db.PoolConfig("postgres://app:secret@"+addr+"/aumkeeper?sslmode=disable&connect_timeout=1&pool_min_conns=0", func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// refusedAddr is a local address with nothing listening.
func refusedAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// silentAddr accepts connections and never answers, like a hung server.
func silentAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				buf := make([]byte, 256)
				for {
					if _, err := c.Read(buf); err != nil {
						c.Close()
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// A well-formed session token (43 base64url characters) that the app must
// look up in the database.
var drillSession = &http.Cookie{Name: handlers.SessionCookie, Value: strings.Repeat("A", 43)}

// leaks reports internal details that must never reach a browser.
func leaks(body, addr string) string {
	for _, s := range []string{addr, "dial tcp", "SQLSTATE", "pgx", "secret", "connection refused", "timeout:"} {
		if strings.Contains(body, s) {
			return s
		}
	}
	return ""
}

func TestDatabaseDownDrill(t *testing.T) {
	for name, addr := range map[string]string{
		"refused": refusedAddr(t),
		"hung":    silentAddr(t),
	} {
		t.Run(name, func(t *testing.T) {
			mux := buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), deadPool(t, addr), mail.Disabled{})
			serve := func(method, path string, form url.Values, cookie *http.Cookie) (*httptest.ResponseRecorder, time.Duration) {
				var body *strings.Reader
				if form != nil {
					body = strings.NewReader(form.Encode())
				} else {
					body = strings.NewReader("")
				}
				req := httptest.NewRequest(method, path, body)
				if form != nil {
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				}
				if cookie != nil {
					req.AddCookie(cookie)
				}
				rec := httptest.NewRecorder()
				start := time.Now()
				mux.ServeHTTP(rec, req)
				return rec, time.Since(start)
			}

			// Liveness stays green so Fly does not restart machines;
			// readiness reports the outage to the uptime monitor.
			if rec, _ := serve(http.MethodGet, "/healthz", nil, nil); rec.Code != http.StatusOK {
				t.Errorf("/healthz = %d, want 200", rec.Code)
			}
			if rec, took := serve(http.MethodGet, "/readyz", nil, nil); rec.Code != http.StatusServiceUnavailable || took > 5*time.Second {
				t.Errorf("/readyz = %d in %v, want 503 within 5s", rec.Code, took)
			}

			// The public home page still renders.
			if rec, _ := serve(http.MethodGet, "/", nil, nil); rec.Code != http.StatusOK {
				t.Errorf("/ = %d, want 200", rec.Code)
			}

			// Signed-in pages say "unavailable", keep the session and do
			// not bounce the user to sign in.
			for _, p := range []string{"/dashboard", "/products", "/customers", "/tasks", "/staffs", "/timeclock"} {
				rec, took := serve(http.MethodGet, p, nil, drillSession)
				if rec.Code != http.StatusServiceUnavailable {
					t.Errorf("GET %s = %d (Location %q), want 503", p, rec.Code, rec.Header().Get("Location"))
				}
				if took > 5*time.Second {
					t.Errorf("GET %s took %v", p, took)
				}
				if rec.Header().Get("Retry-After") == "" {
					t.Errorf("GET %s: no Retry-After", p)
				}
				if leak := leaks(rec.Body.String(), addr); leak != "" {
					t.Errorf("GET %s leaks %q", p, leak)
				}
				for _, c := range rec.Result().Cookies() {
					if c.Name == handlers.SessionCookie {
						t.Errorf("GET %s changed the session cookie during an outage", p)
					}
				}
			}

			// Saving a form fails safely too.
			rec, took := serve(http.MethodPost, "/addproduct", url.Values{"name": {"Latte"}, "price": {"4.50"}}, drillSession)
			if rec.Code != http.StatusServiceUnavailable || took > 5*time.Second {
				t.Errorf("POST /addproduct = %d in %v, want 503 within 5s", rec.Code, took)
			}

			// Without a session, the usual sign-in redirect still applies.
			if rec, _ := serve(http.MethodGet, "/dashboard", nil, nil); rec.Header().Get("Location") != "/?err=signin" {
				t.Errorf("signed-out /dashboard Location = %q", rec.Header().Get("Location"))
			}

			// Asking for a sign-in link must not claim an email was sent.
			rec, took = serve(http.MethodPost, "/auth/start", url.Values{"email": {"ann@example.com"}}, nil)
			if strings.Contains(rec.Header().Get("Location"), "check-email") {
				t.Errorf("POST /auth/start during outage sent the user to check their email")
			}
			if took > 10*time.Second {
				t.Errorf("POST /auth/start took %v", took)
			}
			if leak := leaks(rec.Body.String()+rec.Header().Get("Location"), addr); leak != "" {
				t.Errorf("POST /auth/start leaks %q", leak)
			}
		})
	}
}
