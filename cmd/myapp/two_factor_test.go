package main

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/totp"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Two-factor sign-in (#468, part 1). An owner turns it on with an
// authenticator app; from then on a session that used the email link
// opens nothing until a code is entered, a code works once, recovery
// codes work once, and five wrong codes end the session. The owner can
// require it for the business's owner and admins: an admin without it
// reaches only the setup page and can't save anything; a member is not
// affected. All people and businesses are synthetic.
func TestTwoFactorSignIn(t *testing.T) {
	ctx := context.Background()
	owner, acct, pool := signedInOwner(t, ctx, "e2e_two_factor")
	accounts := repository.NewAccountRepository(repository.New(pool))
	app := owner.app

	// A second session of the owner, opened before two-factor is on.
	otherDevice := newSession(t, ctx, accounts, app, acct.User.ID, "o")

	// Setup: a key to add to the app, then the first code turns it on.
	mustOK(t, owner.do(http.MethodPost, "/account/two-factor/setup", nil))
	page := owner.page("/account/two-factor")
	secret := userSecret(t, ctx, pool, acct.User.ID)
	if !strings.Contains(page, totp.Grouped(secret)) || !strings.Contains(page, "otpauth://totp/AumKeeper:") {
		t.Fatal("setup page must show the key and the authenticator link")
	}
	if rec := owner.do(http.MethodPost, "/account/two-factor/confirm", url.Values{"code": {wrongCode(secret)}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "4 tries left") {
		t.Fatalf("wrong setup code: got %d", rec.Code)
	}
	// Keep the step: replaying it later must fail even if a new 30-second
	// window has started by then.
	enableStep := totp.Step(time.Now())
	rec := owner.do(http.MethodPost, "/account/two-factor/confirm", url.Values{"code": {totp.Code(secret, enableStep)}})
	codes := regexp.MustCompile(`<span>([a-z2-9]{5}-[a-z2-9]{5})</span>`).FindAllStringSubmatch(rec.Body.String(), -1)
	if rec.Code != http.StatusOK || len(codes) != 10 {
		t.Fatalf("turn on: got %d with %d recovery codes, want 200 with 10", rec.Code, len(codes))
	}
	// Turning it on ended the other device's session; this one stays.
	otherDevice.expect(http.MethodGet, "/dashboard", nil, "/", "err", "signin")
	owner.page("/dashboard")

	// A new sign-in by email link waits for a code.
	link := strings.Repeat("l", 40) + "468"
	if err := accounts.CreateLoginToken(ctx, acct.User.ID, scheduleTokenHash(link), time.Now().Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	laptop := &browser{t: t, app: app, cookies: map[string]string{}}
	laptop.expect(http.MethodPost, "/auth/verify", url.Values{"token": {link}}, "/auth/two-factor", "", "")
	laptop.expect(http.MethodGet, "/dashboard", nil, "/auth/two-factor", "", "")
	laptop.expect(http.MethodGet, "/onboarding", nil, "/auth/two-factor", "", "")
	// A write is refused before any handler runs: nothing is saved.
	laptop.expect(http.MethodPost, "/addcustomer", url.Values{"firstName": {"Pending"}, "lastName": {"Write"}}, "/auth/two-factor", "", "")
	if n := count(t, ctx, pool, `SELECT count(*) FROM customers WHERE first_name = 'Pending'`); n != 0 {
		t.Fatalf("a waiting session saved %d customers", n)
	}
	if !strings.Contains(laptop.page("/auth/two-factor"), "Enter your sign-in code") {
		t.Fatal("code page missing")
	}
	if rec := laptop.do(http.MethodPost, "/auth/two-factor", url.Values{"code": {wrongCode(secret)}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "4 tries left") {
		t.Fatalf("wrong code: got %d", rec.Code)
	}
	// The code that turned it on was already used: refused.
	if rec := laptop.do(http.MethodPost, "/auth/two-factor", url.Values{"code": {totp.Code(secret, enableStep)}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("replayed code: got %d, want 422", rec.Code)
	}
	// A recovery code works once.
	laptop.expect(http.MethodPost, "/auth/two-factor", url.Values{"code": {strings.ToUpper(codes[0][1])}}, "/dashboard", "", "")
	laptop.page("/dashboard")
	laptop.expect(http.MethodGet, "/auth/two-factor", nil, "/dashboard", "", "")

	// An authenticator code from the app opens a waiting session.
	tablet := newSession(t, ctx, accounts, app, acct.User.ID, "q")
	tablet.expect(http.MethodGet, "/dashboard", nil, "/auth/two-factor", "", "")
	tablet.expect(http.MethodPost, "/auth/two-factor", url.Values{"code": {totp.Code(secret, totp.Step(time.Now())+1)}}, "/dashboard", "", "")
	tablet.page("/dashboard")

	phone := newSession(t, ctx, accounts, app, acct.User.ID, "p")
	if rec := phone.do(http.MethodPost, "/auth/two-factor", url.Values{"code": {codes[0][1]}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("used recovery code: got %d, want 422", rec.Code)
	}
	// Five wrong codes end the session; a new link is needed.
	for i := 0; i < 3; i++ {
		phone.do(http.MethodPost, "/auth/two-factor", url.Values{"code": {wrongCode(secret)}})
	}
	phone.expect(http.MethodPost, "/auth/two-factor", url.Values{"code": {wrongCode(secret)}}, "/", "err", "signin")
	if _, ok := phone.cookies["aumkeeper_session"]; ok {
		t.Fatal("session cookie must be cleared after too many wrong codes")
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM sessions WHERE token_hash = $1`, scheduleTokenHash(sessionToken("p"))); n != 0 {
		t.Fatal("session must be deleted after too many wrong codes")
	}

	// The business requires two-factor for its owner and admins.
	admin := addMember(t, ctx, pool, accounts, app, acct.Workspace.ID, "admin@e2e-two-factor.test", domain.RoleAdmin, "a")
	member := addMember(t, ctx, pool, accounts, app, acct.Workspace.ID, "member@e2e-two-factor.test", domain.RoleMember, "m")
	mustOK(t, owner.do(http.MethodPost, "/account/two-factor/require", url.Values{"on": {"1"}}))
	admin.expect(http.MethodGet, "/dashboard", nil, "/account/two-factor", "", "")
	if rec := admin.do(http.MethodPost, "/addcustomer", url.Values{"firstName": {"Admin"}, "lastName": {"Write"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("admin without two-factor saving: got %d, want 403", rec.Code)
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM customers WHERE first_name = 'Admin'`); n != 0 {
		t.Fatal("an admin without two-factor saved a customer")
	}
	if !strings.Contains(admin.page("/account/two-factor"), "requires two-factor sign-in") {
		t.Fatal("setup page must say the business requires it")
	}
	member.page("/dashboard")
	// The owner can't turn it off while the business requires it, and an
	// admin can't change the requirement.
	if rec := owner.do(http.MethodPost, "/account/two-factor/disable", url.Values{"code": {codes[2][1]}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("disable while required: got %d, want 422", rec.Code)
	}
	if rec := admin.do(http.MethodPost, "/account/two-factor/require", url.Values{"on": {"0"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("admin changing the requirement: got %d, want 403", rec.Code)
	}
	mustOK(t, owner.do(http.MethodPost, "/account/two-factor/require", url.Values{"on": {"0"}}))
	admin.page("/dashboard")
	if rec := owner.do(http.MethodPost, "/account/two-factor/disable", url.Values{"code": {codes[1][1]}}); rec.Code != http.StatusOK {
		t.Fatalf("disable with a recovery code: got %d, want 200", rec.Code)
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`, acct.User.ID); n != 0 {
		t.Fatal("turning off must remove the recovery codes")
	}
}

// sessionToken is a session cookie value for tests (43 characters).
func sessionToken(tag string) string { return strings.Repeat("s", 42) + tag }

func newSession(t *testing.T, ctx context.Context, accounts repository.AccountRepository, app http.Handler, userID int, tag string) *browser {
	t.Helper()
	token := sessionToken(tag)
	if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
}

func addMember(t *testing.T, ctx context.Context, pool *pgxpool.Pool, accounts repository.AccountRepository, app http.Handler, workspaceID int, email, role, tag string) *browser {
	t.Helper()
	u, err := accounts.UpsertUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, workspaceID, u.ID, role); err != nil {
		t.Fatal(err)
	}
	return newSession(t, ctx, accounts, app, u.ID, tag)
}

func userSecret(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID int) []byte {
	t.Helper()
	var secret []byte
	if err := pool.QueryRow(ctx, `SELECT secret FROM user_two_factor WHERE user_id = $1`, userID).Scan(&secret); err != nil {
		t.Fatal(err)
	}
	return secret
}

// wrongCode is a six-digit code that matches none of the steps checked now.
func wrongCode(secret []byte) string {
	now := totp.Step(time.Now())
	for _, c := range []string{"000000", "111111", "222222", "333333"} {
		ok := true
		for s := now - 2; s <= now+2; s++ {
			if totp.Code(secret, s) == c {
				ok = false
			}
		}
		if ok {
			return c
		}
	}
	panic("no wrong code")
}

func count(t *testing.T, ctx context.Context, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustOK(t *testing.T, rec interface{ Result() *http.Response }) {
	t.Helper()
	if res := rec.Result(); res.StatusCode != http.StatusOK {
		t.Fatalf("got %d %q, want 200", res.StatusCode, res.Header.Get("Location"))
	}
}
