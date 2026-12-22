package main

import (
	"context"
	"fmt"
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

// TestReturnAfterSignIn (#1198): an owner who opens /online-store from an
// email while signed out is taken back there after the sign-in link, not to
// the dashboard. Without the remembered page, or with one that isn't a local
// path, sign-in works as before; a new person still sets up their business.
func TestReturnAfterSignIn(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_return_after_signin")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	// Each sign-in comes from its own address, so the per-address sign-in
	// limit (5 per 15 minutes) never interferes.
	client := 0
	send := func(method, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", 10+client)
		if method == http.MethodGet {
			// A page opened in the browser, as from the email's link.
			req.Header.Set("Sec-Fetch-Mode", "navigate")
			req.Header.Set("Sec-Fetch-Dest", "document")
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		for _, c := range cookies {
			if c != nil {
				req.AddCookie(c)
			}
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	cookie := func(rec *httptest.ResponseRecorder, name string) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if c.Name == name && c.MaxAge >= 0 {
				return c
			}
		}
		return nil
	}
	// signIn runs the emailed-link sign-in and returns the session and
	// where the sign-in link sent the person.
	signIn := func(email string, extra ...*http.Cookie) (*http.Cookie, string) {
		t.Helper()
		client++
		before := len(mailer.sent)
		if rec := send(http.MethodPost, "/auth/start", url.Values{"email": {email}}, extra...); rec.Code != http.StatusSeeOther {
			t.Fatalf("start: %d", rec.Code)
		}
		if len(mailer.sent) != before+1 {
			t.Fatal("no new sign-in email was sent")
		}
		var token string
		for _, w := range strings.Fields(mailer.sent[len(mailer.sent)-1].Body) {
			if strings.HasPrefix(w, origin+"/auth/verify?token=") {
				u, _ := url.Parse(w)
				token = u.Query().Get("token")
			}
		}
		if token == "" {
			t.Fatal("no sign-in link emailed")
		}
		rec := send(http.MethodPost, "/auth/verify", url.Values{"token": {token}}, extra...)
		session := cookie(rec, handlers.SessionCookie)
		if session == nil {
			t.Fatalf("verify: %d, no session", rec.Code)
		}
		return session, rec.Header().Get("Location")
	}

	// A new person with the remembered page still sets up their business.
	const email = "return-owner@example.test"
	away := send(http.MethodGet, "/online-store", nil)
	remembered := cookie(away, "aum_return")
	if away.Code != http.StatusSeeOther || remembered == nil || !remembered.HttpOnly {
		t.Fatalf("signed-out /online-store: %d, cookie %v", away.Code, remembered)
	}
	session, dest := signIn(email, remembered)
	if dest != "/onboarding" {
		t.Fatalf("new person after sign-in: %q, want /onboarding", dest)
	}
	if rec := send(http.MethodPost, "/onboarding", url.Values{"fullName": {"Ret Owner"}, "businessName": {"Return Glass"}, "state": {"Texas"}}, session); rec.Code != http.StatusSeeOther {
		t.Fatalf("create workspace: %d", rec.Code)
	}

	// The emailed link, signed out: back to the page after signing in.
	away = send(http.MethodGet, "/online-store", nil)
	if loc := away.Header().Get("Location"); loc != "/?err=signin" {
		t.Fatalf("signed-out redirect %q", loc)
	}
	if _, dest := signIn(email, cookie(away, "aum_return")); dest != "/online-store" {
		t.Fatalf("after sign-in: %q, want /online-store", dest)
	}

	// No remembered page: the usual first page.
	if _, dest := signIn(email); dest != "/dashboard" {
		t.Fatalf("plain sign-in: %q, want /dashboard", dest)
	}
	// A forged cookie that points off the site is ignored (more cases in
	// api/handlers' TestReturnPath).
	if _, dest := signIn(email, &http.Cookie{Name: "aum_return", Value: url.QueryEscape("/../\\evil.test")}); dest != "/dashboard" {
		t.Fatalf("forged return: %q, want /dashboard", dest)
	}
	// A signed-out form post is sent to sign in but never remembered.
	post := send(http.MethodPost, "/online-store", url.Values{"action": {"go-online"}})
	if post.Header().Get("Location") != "/?err=signin" || cookie(post, "aum_return") != nil {
		t.Fatalf("signed-out POST: %d %q, remembered=%v", post.Code, post.Header().Get("Location"), cookie(post, "aum_return") != nil)
	}
}
