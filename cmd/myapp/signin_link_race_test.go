package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Sign-in emails per address (#142): the 2-minute gap and the hourly and
// daily caps hold when requests for one address arrive together, from
// different visitors, through the real router on Postgres. Before, each
// request checked the limits and then stored its link in separate steps,
// so all of them passed and each sent an email.
func TestSignInLinkLimitsHoldUnderConcurrency(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_signin_link_race")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	mailer := &lockedMailer{}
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
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)

	// startTogether posts the sign-in form once per address, each from its
	// own visitor, all at the same moment, and returns the redirects.
	visitors := 0
	startTogether := func(emails ...string) []string {
		t.Helper()
		redirects := make([]string, len(emails))
		var wg sync.WaitGroup
		begin := make(chan struct{})
		for i, email := range emails {
			visitors++
			req := httptest.NewRequest(http.MethodPost, "https://app.test/auth/start", strings.NewReader(url.Values{"email": {email}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "https://app.test")
			req.Header.Set("Fly-Client-IP", "198.51.100."+itoa(visitors))
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := httptest.NewRecorder()
				<-begin
				app.ServeHTTP(rec, req)
				redirects[i] = rec.Header().Get("Location")
			}()
		}
		close(begin)
		wg.Wait()
		return redirects
	}
	links := `SELECT count(*) FROM login_tokens t JOIN users u ON u.id = t.user_id WHERE u.email = $1`

	// Eight visitors ask for a link for the same new address at once: one
	// email, one link, and everyone is told to check the inbox.
	const owner = "new-owner@race.test"
	same := make([]string, 8)
	for i := range same {
		same[i] = owner
	}
	for i, loc := range startTogether(same...) {
		if !strings.HasPrefix(loc, "/auth/check-email") {
			t.Errorf("request %d for the same address: redirect %q, want /auth/check-email", i+1, loc)
		}
	}
	if n := sentTo(owner); n != 1 {
		t.Errorf("8 requests at once for one address sent %d emails, want 1", n)
	}
	if n := count(links, owner); n != 1 {
		t.Errorf("8 requests at once for one address stored %d links, want 1", n)
	}
	if n := count(`SELECT count(*) FROM users WHERE email = $1`, owner); n != 1 {
		t.Errorf("%d users for one address, want 1", n)
	}

	// The gap still applies afterwards: asking again right away sends nothing.
	startTogether(owner)
	if n := sentTo(owner); n != 1 {
		t.Errorf("a request inside the 2-minute gap sent an email (%d in total)", n)
	}

	// Different addresses asking at the same moment don't hold each other up.
	others := []string{"a@race.test", "b@race.test", "c@race.test", "d@race.test"}
	for i, loc := range startTogether(others...) {
		if !strings.HasPrefix(loc, "/auth/check-email") {
			t.Errorf("%s: redirect %q, want /auth/check-email", others[i], loc)
		}
	}
	for _, email := range others {
		if sent, stored := sentTo(email), count(links, email); sent != 1 || stored != 1 {
			t.Errorf("%s: %d emails and %d links, want 1 and 1", email, sent, stored)
		}
	}

	// The hourly and daily caps, with the gap switched off so only the
	// caps decide: 12 requests at once never store more than the cap.
	accounts := repository.NewAccountRepository(repository.New(pool))
	capped, err := accounts.UpsertUser(ctx, "capped@race.test")
	if err != nil {
		t.Fatal(err)
	}
	hashes := 0
	issueTogether := func(n int, limits repository.LoginLinkLimits) (issued, tooMany int) {
		t.Helper()
		// A minute ahead of the database clock, so no stored link looks
		// newer than "now".
		now := time.Now().Add(time.Minute)
		var wg sync.WaitGroup
		var mu sync.Mutex
		begin := make(chan struct{})
		for i := 0; i < n; i++ {
			hashes++
			_, hash := authToken("capped" + itoa(hashes))
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-begin
				got, err := accounts.IssueLoginToken(ctx, capped.ID, hash, now, now.Add(30*time.Minute), limits)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					t.Errorf("issue link: %v", err)
				case got == repository.LoginLinkIssued:
					issued++
				case got == repository.LoginLinkTooMany:
					tooMany++
				default:
					t.Errorf("issue link: unexpected result %d", got)
				}
			}()
		}
		close(begin)
		wg.Wait()
		return issued, tooMany
	}
	stored := `SELECT count(*) FROM login_tokens WHERE user_id = $1`
	if issued, tooMany := issueTogether(12, repository.LoginLinkLimits{PerHour: 5, PerDay: 10}); issued != 5 || tooMany != 7 {
		t.Errorf("hourly cap of 5 with 12 requests at once: %d issued and %d refused, want 5 and 7", issued, tooMany)
	}
	if n := count(stored, capped.ID); n != 5 {
		t.Errorf("hourly cap of 5: %d links stored", n)
	}
	if issued, tooMany := issueTogether(12, repository.LoginLinkLimits{PerHour: 100, PerDay: 10}); issued != 5 || tooMany != 7 {
		t.Errorf("daily cap of 10 with 5 already sent and 12 requests at once: %d issued and %d refused, want 5 and 7", issued, tooMany)
	}
	if n := count(stored, capped.ID); n != 10 {
		t.Errorf("daily cap of 10: %d links stored", n)
	}

	// A link for a user who doesn't exist is refused, not stored.
	_, ghost := authToken("ghost")
	if _, err := accounts.IssueLoginToken(ctx, 999999, ghost, time.Now(), time.Now().Add(time.Minute), repository.LoginLinkLimits{PerHour: 5, PerDay: 10}); err == nil {
		t.Error("issuing a link for an unknown user should fail")
	}
	if n := count(`SELECT count(*) FROM login_tokens WHERE token_hash = $1`, ghost); n != 0 {
		t.Error("a link for an unknown user was stored")
	}
}
