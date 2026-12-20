package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/totp"
)

// TestPlatformAdminTwoFactor drives the real router as a platform admin
// whose account owns no business (#1118). Before, /account/two-factor
// needed a business, so such an account was protected only by its mailbox.
//
// The administrator turns two-factor on, gets recovery codes, signs in
// again by emailed link and reaches /admin only after a code; a wrong code
// opens nothing. Turning it off works with a code. Someone with no
// business who is not staff is still sent to /onboarding and can't start
// a setup. All people are synthetic.
func TestPlatformAdminTwoFactor(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("ADMIN_EMAILS", "staff-2fa@platform.test")
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_platform_admin_2fa")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	staff, err := accounts.UpsertUser(ctx, "staff-2fa@platform.test")
	if err != nil {
		t.Fatal(err)
	}
	visitor, err := accounts.UpsertUser(ctx, "visitor-2fa@elsewhere.test")
	if err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)

	// A visitor with no business is still sent to set one up, from the
	// page and from every action, and no setup is started for them.
	visitorB := newSession(t, ctx, accounts, app, visitor.ID, "v")
	visitorB.expect(http.MethodGet, "/account/two-factor", nil, "/onboarding", "", "")
	visitorB.expect(http.MethodPost, "/account/two-factor/setup", nil, "/onboarding", "", "")
	if n := count(t, ctx, pool, `SELECT count(*) FROM user_two_factor WHERE user_id = $1`, visitor.ID); n != 0 {
		t.Fatal("a visitor with no business started a two-factor setup")
	}

	// The administrator, with no business, opens the settings page.
	staffB := newSession(t, ctx, accounts, app, staff.ID, "t")
	otherDevice := newSession(t, ctx, accounts, app, staff.ID, "u")
	page := staffB.page("/account/two-factor")
	if !strings.Contains(page, `href="/admin"`) {
		t.Fatal("the settings page of an administrator with no business must link back to /admin")
	}

	// Setup: key, a wrong code is refused, the first right code turns it
	// on and shows ten recovery codes.
	mustOK(t, staffB.do(http.MethodPost, "/account/two-factor/setup", nil))
	secret := userSecret(t, ctx, pool, staff.ID)
	if !strings.Contains(staffB.page("/account/two-factor"), totp.Grouped(secret)) {
		t.Fatal("setup page must show the key")
	}
	if rec := staffB.do(http.MethodPost, "/account/two-factor/confirm", url.Values{"code": {wrongCode(secret)}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong setup code: got %d, want 422", rec.Code)
	}
	rec := staffB.do(http.MethodPost, "/account/two-factor/confirm", url.Values{"code": {totp.Code(secret, totp.Step(time.Now()))}})
	codes := regexp.MustCompile(`<span>([a-z2-9]{5}-[a-z2-9]{5})</span>`).FindAllStringSubmatch(rec.Body.String(), -1)
	if rec.Code != http.StatusOK || len(codes) != 10 {
		t.Fatalf("turn on: got %d with %d recovery codes, want 200 with 10", rec.Code, len(codes))
	}
	// The other device was signed out; this one still reaches /admin.
	otherDevice.expect(http.MethodGet, "/admin", nil, "/", "err", "signin")
	staffB.page("/admin")

	// A new sign-in by emailed link waits for a code; /admin stays closed.
	link := strings.Repeat("k", 40) + "118"
	if err := accounts.CreateLoginToken(ctx, staff.ID, scheduleTokenHash(link), time.Now().Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	laptop := &browser{t: t, app: app, cookies: map[string]string{}}
	laptop.expect(http.MethodPost, "/auth/verify", url.Values{"token": {link}}, "/auth/two-factor", "", "")
	laptop.expect(http.MethodGet, "/admin", nil, "/auth/two-factor", "", "")
	laptop.expect(http.MethodGet, "/admin/prospects", nil, "/auth/two-factor", "", "")
	// A wrong code opens nothing.
	if rec := laptop.do(http.MethodPost, "/auth/two-factor", url.Values{"code": {wrongCode(secret)}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong sign-in code: got %d, want 422", rec.Code)
	}
	laptop.expect(http.MethodGet, "/admin", nil, "/auth/two-factor", "", "")
	// The right code opens the session; with no business it lands on /admin.
	laptop.expect(http.MethodPost, "/auth/two-factor", url.Values{"code": {totp.Code(secret, totp.Step(time.Now())+1)}}, "/dashboard", "", "")
	laptop.expect(http.MethodGet, "/dashboard", nil, "/admin", "", "")
	laptop.page("/admin")
	laptop.page("/admin/prospects")

	// New recovery codes and turning it off both need a code.
	if rec := laptop.do(http.MethodPost, "/account/two-factor/disable", url.Values{"code": {wrongCode(secret)}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("disable with a wrong code: got %d, want 422", rec.Code)
	}
	if rec := laptop.do(http.MethodPost, "/account/two-factor/disable", url.Values{"code": {codes[0][1]}}); rec.Code != http.StatusOK {
		t.Fatalf("disable with a recovery code: got %d, want 200", rec.Code)
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM user_recovery_codes WHERE user_id = $1`, staff.ID); n != 0 {
		t.Fatal("turning off must remove the recovery codes")
	}
	// There is no business to require it for.
	if rec := laptop.do(http.MethodPost, "/account/two-factor/require", url.Values{"on": {"1"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("require with no business: got %d, want 403", rec.Code)
	}
	// Still a member of no business.
	if n := count(t, ctx, pool, `SELECT count(*) FROM workspace_members WHERE user_id = $1`, staff.ID); n != 0 {
		t.Fatal("the administrator must own no business")
	}
}
