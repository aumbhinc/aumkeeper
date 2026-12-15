package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
)

// #142: asking for a sign-in email is limited per visitor IP and by a gap
// per address that grows from 2 minutes, the answer is the same whether or
// not the address has an account, and a stranger's requests never keep the
// owner from signing in. Runs through the real router on Postgres.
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

	// The owner, from another IP, asks inside the gap the attacker set off:
	// same answer, no new email, and the email already in the inbox signs
	// them in, in their own browser.
	const victim = "victim0@lockout.test"
	if n := sentTo(victim); n != 1 {
		t.Fatalf("victim got %d emails from the attacker's requests, want 1", n)
	}
	if loc := ask("203.0.113.50", victim); !strings.HasPrefix(loc, "/auth/check-email") {
		t.Errorf("owner's request: %q, want /auth/check-email", loc)
	}
	if n := sentTo(victim); n != 1 {
		t.Errorf("owner's request inside the gap sent another email (%d in total)", n)
	}
	verify := httptest.NewRequest(http.MethodPost, "https://app.test/auth/verify", strings.NewReader(url.Values{"token": {newestToken(t, mailer, victim)}}.Encode()))
	verify.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	verify.Header.Set("Origin", "https://app.test")
	verify.Header.Set("Fly-Client-IP", "203.0.113.50")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, verify)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Set-Cookie"), handlers.SessionCookie+"=") {
		t.Fatalf("owner signing in with the email in the inbox: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// Signed in, the link is used, so it no longer holds the gap: a link
	// for another device is sent at once.
	ask("203.0.113.51", victim)
	if n := sentTo(victim); n != 2 {
		t.Errorf("owner asking after signing in: %d emails in total, want 2", n)
	}

	// The gap grows with each link in a day, on Postgres: with two links
	// sent, a third waits 4 minutes after the newest.
	const grows = "grows@lockout.test"
	age := func(minutes int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			UPDATE login_tokens SET created_at = created_at - make_interval(mins => $2)
			WHERE user_id = (SELECT id FROM users WHERE email = $1)`, grows, minutes); err != nil {
			t.Fatal(err)
		}
	}
	ask("203.0.113.60", grows)
	age(3) // 2-minute gap after one link: passed
	ask("203.0.113.61", grows)
	if n := sentTo(grows); n != 2 {
		t.Fatalf("second link after 3 minutes: %d emails, want 2", n)
	}
	age(3) // 4-minute gap after two links: not yet
	if loc := ask("203.0.113.62", grows); !strings.HasPrefix(loc, "/auth/check-email") {
		t.Errorf("request inside the longer gap: %q, want /auth/check-email", loc)
	}
	if n := sentTo(grows); n != 2 {
		t.Errorf("third link 3 minutes after the second: %d emails, want 2", n)
	}
	age(2) // now 5 minutes
	ask("203.0.113.63", grows)
	if n := sentTo(grows); n != 3 {
		t.Errorf("third link 5 minutes after the second: %d emails, want 3", n)
	}
}

// newestToken is the token in the newest sign-in email to the address.
func newestToken(t *testing.T, m *lockedMailer, email string) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	const prefix = "https://app.test/auth/verify?token="
	for i := len(m.sent) - 1; i >= 0; i-- {
		if m.sent[i].To != email {
			continue
		}
		for _, word := range strings.Fields(m.sent[i].Body) {
			if strings.HasPrefix(word, prefix) {
				return strings.TrimPrefix(word, prefix)
			}
		}
	}
	t.Fatalf("no sign-in email to %s", email)
	return ""
}
