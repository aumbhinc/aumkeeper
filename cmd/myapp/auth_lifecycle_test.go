package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// authToken is a token shaped like the app's own (43 URL-safe characters)
// and the SHA-256 hash the database keeps.
func authToken(seed string) (string, []byte) {
	raw := sha256.Sum256([]byte(seed))
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	return token, hash[:]
}

// postRaced sends the same form from n separate devices at once and
// returns how many were redirected (accepted).
func postRaced(app http.Handler, n int, path string, form url.Values) int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "https://app.test")
			rec := httptest.NewRecorder()
			<-start
			app.ServeHTTP(rec, req)
			if rec.Code == http.StatusSeeOther {
				mu.Lock()
				accepted++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	return accepted
}

// Sign-in links and sessions through the real router (#547, #142): a link
// works once, only before it expires, and only one of several devices
// racing to use it gets a session. Using a link ends the person's other
// unused links. An expired session is signed out and can't save; a used
// one is renewed; signing out ends that session only. Sign-in emails are
// limited per visitor.
func TestSignInLinksAndSessions(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_auth_lifecycle")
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
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "links@auth.test")
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	device := func() *browser { return &browser{t: t, app: app, cookies: map[string]string{}} }

	seeds := 0
	link := func(expires time.Time) (string, []byte) {
		t.Helper()
		seeds++
		token, hash := authToken("link" + strconv.Itoa(seeds))
		if err := accounts.CreateLoginToken(ctx, owner.User.ID, hash, expires); err != nil {
			t.Fatal(err)
		}
		return token, hash
	}
	sessions := `SELECT count(*) FROM sessions WHERE user_id = $1`
	unused := `SELECT count(*) FROM login_tokens WHERE token_hash = $1 AND used_at IS NULL`
	refused := func(what string, b *browser, token string) {
		t.Helper()
		before := count(sessions, owner.User.ID)
		rec := b.do(http.MethodPost, "/auth/verify", url.Values{"token": {token}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid, expired or already used") {
			t.Errorf("%s: got %d %q, want 400", what, rec.Code, rec.Header().Get("Location"))
		}
		if !strings.Contains(rec.Body.String(), "Get a new link") || strings.Contains(rec.Body.String(), "authenticator app") {
			t.Errorf("%s: expected a fresh link option without a second-factor prompt", what)
		}
		if _, ok := b.cookies[handlers.SessionCookie]; ok {
			t.Errorf("%s: a session cookie was set", what)
		}
		if after := count(sessions, owner.User.ID); after != before {
			t.Errorf("%s: %d sessions became %d", what, before, after)
		}
	}

	// An expired link signs nobody in and stays unused.
	expired, expiredHash := link(time.Now().Add(-time.Minute))
	refused("expired link", device(), expired)
	if count(unused, expiredHash) != 1 {
		t.Error("an expired link should be left as it was")
	}

	// Opening a link doesn't use it (mail scanners open links); confirming does.
	token, hash := link(time.Now().Add(30 * time.Minute))
	phone := device()
	if rec := phone.do(http.MethodGet, "/auth/verify?token="+token, nil); rec.Code != http.StatusOK || count(unused, hash) != 1 {
		t.Fatalf("opening the link: %d, unused %d", rec.Code, count(unused, hash))
	} else if body := rec.Body.String(); !strings.Contains(body, "If you use two-factor sign-in") ||
		!strings.Contains(body, "authenticator app") || !strings.Contains(body, "recovery code") {
		t.Error("confirmation should explain the possible second step before the link is used")
	}
	phone.expect(http.MethodPost, "/auth/verify", url.Values{"token": {token}}, "/dashboard", "", "")
	phone.page("/dashboard")

	// Used once, the link is dead, on this device and any other.
	refused("replayed link, same device", device(), token)
	refused("replayed link, other device", device(), token)

	// Several devices racing with one link: exactly one session.
	raced, _ := link(time.Now().Add(30 * time.Minute))
	before := count(sessions, owner.User.ID)
	if won := postRaced(app, 8, "/auth/verify", url.Values{"token": {raced}}); won != 1 {
		t.Errorf("racing devices: %d signed in, want 1", won)
	}
	if after := count(sessions, owner.User.ID); after != before+1 {
		t.Errorf("racing devices: %d sessions became %d, want one more", before, after)
	}

	// Asking twice leaves two links in the inbox. Using the newer one
	// ends the older, so a forwarded or leaked email can't be used later.
	older, olderHash := link(time.Now().Add(30 * time.Minute))
	newer, _ := link(time.Now().Add(30 * time.Minute))
	device().expect(http.MethodPost, "/auth/verify", url.Values{"token": {newer}}, "/dashboard", "", "")
	if count(unused, olderHash) != 0 {
		t.Error("signing in should end the person's other unused links")
	}
	refused("older link after a newer one was used", device(), older)

	// An expired session is signed out: no pages, no saves.
	session := func(expires time.Time) (*browser, []byte) {
		t.Helper()
		seeds++
		token, hash := authToken("session" + strconv.Itoa(seeds))
		if err := accounts.CreateSession(ctx, owner.User.ID, hash, expires); err != nil {
			t.Fatal(err)
		}
		b := device()
		b.cookies[handlers.SessionCookie] = token
		return b, hash
	}
	stale, _ := session(time.Now().Add(-time.Minute))
	stale.expect(http.MethodGet, "/dashboard", nil, "/", "err", "signin")
	customers := `SELECT count(*) FROM customers WHERE workspace_id = $1`
	stale.expect(http.MethodPost, "/addcustomer", url.Values{"firstName": {"Stale"}, "lastName": {"Session"}}, "/", "err", "signin")
	if n := count(customers, owner.Workspace.ID); n != 0 {
		t.Errorf("an expired session saved %d customers", n)
	}

	// A session used in its last 60 days is pushed back out to 90 days;
	// one with longer left is not rewritten.
	daysLeft := func(hash []byte) float64 {
		t.Helper()
		var d float64
		if err := pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM expires_at - NOW()) / 86400 FROM sessions WHERE token_hash = $1`, hash).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	ending, endingHash := session(time.Now().Add(10 * 24 * time.Hour))
	ending.page("/dashboard")
	if d := daysLeft(endingHash); d < 89.9 {
		t.Errorf("a used session with 10 days left should be renewed to 90, has %.1f", d)
	}
	fresh, freshHash := session(time.Now().Add(80 * 24 * time.Hour))
	fresh.page("/dashboard")
	if d := daysLeft(freshHash); d > 80.1 {
		t.Errorf("a session with 80 days left should not be rewritten, has %.1f", d)
	}

	// Signing out ends that session on the server, not the person's others.
	laptop, laptopHash := session(time.Now().Add(24 * time.Hour))
	laptop.page("/dashboard")
	oldCookie := laptop.cookies[handlers.SessionCookie]
	laptop.expect(http.MethodPost, "/auth/logout", nil, "/", "msg", "signedout")
	if count(`SELECT count(*) FROM sessions WHERE token_hash = $1`, laptopHash) != 0 {
		t.Error("signing out should delete the session")
	}
	replayed := device()
	replayed.cookies[handlers.SessionCookie] = oldCookie
	replayed.expect(http.MethodGet, "/dashboard", nil, "/", "err", "signin")
	phone.page("/dashboard")

	// Sign-in emails: five per visitor every 15 minutes; others unaffected.
	start := func(ip, email string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/auth/start", strings.NewReader(url.Values{"email": {email}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Fly-Client-IP", ip)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec.Header().Get("Location")
	}
	for i := 1; i <= 5; i++ {
		if loc := start("203.0.113.7", "visitor"+itoa(i)+"@auth.test"); !strings.HasPrefix(loc, "/auth/check-email") {
			t.Fatalf("sign-in email %d: redirect %q", i, loc)
		}
	}
	sent := len(mailer.sent)
	if loc := start("203.0.113.7", "visitor6@auth.test"); loc != "/?err=busy" {
		t.Errorf("sixth sign-in email from one visitor: redirect %q, want /?err=busy", loc)
	}
	if len(mailer.sent) != sent {
		t.Error("a limited visitor's email was sent anyway")
	}
	if loc := start("203.0.113.8", "visitor6@auth.test"); !strings.HasPrefix(loc, "/auth/check-email") {
		t.Errorf("another visitor: redirect %q", loc)
	}
}

// Invitation links (#142): opening one doesn't use it, an expired one
// adds nobody, devices racing with one link add the person once, and a
// refused acceptance leaves the invitation usable.
func TestInviteLinkExpiryAndRace(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_invite_race")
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
	owner := newAccount(t, ctx, pool, "inviter@auth.test")
	elsewhere := newAccount(t, ctx, pool, "taken@auth.test")
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)

	invite := func(email string, expires time.Time) (string, []byte) {
		t.Helper()
		token, hash := authToken("invite " + email)
		if _, err := pool.Exec(ctx, `INSERT INTO invitations (workspace_id, email, role, invited_by, token_hash, expires_at) VALUES ($1, $2, 'member', $3, $4, $5)`,
			owner.Workspace.ID, email, owner.User.ID, hash, expires); err != nil {
			t.Fatal(err)
		}
		return token, hash
	}
	open := `SELECT count(*) FROM invitations WHERE token_hash = $1 AND accepted_at IS NULL`
	members := `SELECT count(*) FROM workspace_members m JOIN users u ON u.id = m.user_id WHERE u.email = $1`
	accept := func(token string) *httptest.ResponseRecorder {
		b := &browser{t: t, app: app, cookies: map[string]string{}}
		return b.do(http.MethodPost, "/invite", url.Values{"token": {token}})
	}

	// Expired: nobody joins, no session.
	late, _ := invite("late@auth.test", time.Now().Add(-time.Minute))
	if rec := accept(late); rec.Code != http.StatusBadRequest || strings.Contains(rec.Header().Get("Set-Cookie"), handlers.SessionCookie) {
		t.Errorf("expired invite: %d, cookies %q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	if n := count(members, "late@auth.test"); n != 0 {
		t.Errorf("expired invite added %d memberships", n)
	}

	// Opening doesn't use it; racing devices add the person once.
	token, hash := invite("race@auth.test", time.Now().Add(24*time.Hour))
	b := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := b.do(http.MethodGet, "/invite?token="+token, nil); rec.Code != http.StatusOK || count(open, hash) != 1 {
		t.Fatalf("opening the invite: %d, open %d", rec.Code, count(open, hash))
	}
	if won := postRaced(app, 8, "/invite", url.Values{"token": {token}}); won != 1 {
		t.Errorf("racing devices: %d joined, want 1", won)
	}
	if n := count(members, "race@auth.test"); n != 1 {
		t.Errorf("racing devices: %d memberships, want 1", n)
	}
	if n := count(`SELECT count(*) FROM sessions s JOIN users u ON u.id = s.user_id WHERE u.email = 'race@auth.test'`); n != 1 {
		t.Errorf("racing devices: %d sessions, want 1", n)
	}
	if rec := accept(token); rec.Code != http.StatusBadRequest {
		t.Errorf("used invite: %d, want 400", rec.Code)
	}

	// Someone who already has a business is refused, and the invitation
	// stays open (nothing half done).
	taken, takenHash := invite(elsewhere.User.Email, time.Now().Add(24*time.Hour))
	if rec := accept(taken); rec.Code != http.StatusConflict {
		t.Errorf("invite for someone with a business: %d, want 409", rec.Code)
	}
	if count(open, takenHash) != 1 || count(members, elsewhere.User.Email) != 1 {
		t.Error("a refused acceptance should change nothing")
	}
}
