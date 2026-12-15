package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// #142: asking for a sign-in email is limited per visitor IP and by the
// 2-minute gap per address, and the answer is the same whether or not the
// address has an account. Runs through the real router on Postgres.
func TestSignInLimitsPerIPAndSameAnswer(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_signin_lockout")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &lockedMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	sentTo := func(email string) int {
		mailer.mu.Lock()
		defer mailer.mu.Unlock()
		n := 0
		for _, m := range mailer.sent {
			if m.To == email {
				n++
			}
		}
		return n
	}
	ask := func(ip, email string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/auth/start", strings.NewReader(url.Values{"email": {email}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Fly-Client-IP", ip)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec.Header().Get("Location")
	}

	// Same answer for an address that has an account and one that has not.
	const known, unknown = "known@lockout.test", "unknown@lockout.test"
	ask("203.0.113.1", known) // creates the account
	a := ask("203.0.113.2", known)
	b := ask("203.0.113.3", unknown)
	if a != "/auth/check-email?email="+url.QueryEscape(known) ||
		b != "/auth/check-email?email="+url.QueryEscape(unknown) {
		t.Errorf("known and unknown addresses got different answers: %q and %q", a, b)
	}

	// An attacker on one IP can't keep sending: after the per-IP limit the
	// form says "busy" and nothing more is emailed.
	const attacker = "198.51.100.200"
	busy := 0
	for i := 0; i < 8; i++ {
		if ask(attacker, "victim"+itoa(i)+"@lockout.test") == "/?err=busy" {
			busy++
		}
	}
	if busy == 0 {
		t.Error("one IP asked 8 times and was never limited")
	}

	// The owner, from another IP, still gets a link for an address the
	// attacker has been hitting.
	const victim = "victim0@lockout.test"
	if n := sentTo(victim); n != 1 {
		t.Fatalf("victim got %d emails from the attacker's requests, want 1", n)
	}
	if loc := ask("203.0.113.50", victim); !strings.HasPrefix(loc, "/auth/check-email") {
		t.Errorf("owner's request: %q, want /auth/check-email", loc)
	}
}
