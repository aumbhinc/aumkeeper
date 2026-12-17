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
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type captureMailer struct{ sent []mail.Message }

func (c *captureMailer) Send(_ context.Context, m mail.Message) error {
	c.sent = append(c.sent, m)
	return nil
}

// End-to-end sign-up: home form → email link → confirm → workspace setup.
// Runs only against a disposable database (TEST_DATABASE_URL).
func TestOnboardingFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_onboarding")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	mailer := &captureMailer{}
	svc := services.NewOnboardingService(repository.NewAccountRepository(repository.New(pool)), mailer)
	r := render.NewRenderer(loadTemplates(t), false)

	mux := http.NewServeMux()
	h := handlers.NewOnboardingHandler(r, svc, "https://app.test", false)
	mux.Handle("/", handlers.NewHomeHandler(r))
	mux.Handle("/auth/", h)
	mux.Handle("/onboarding", h)

	var cookie *http.Cookie
	do := func(method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Bad email goes back home with a message.
	rec := do(http.MethodPost, "/auth/start", url.Values{"email": {"not-an-email"}})
	if loc := rec.Header().Get("Location"); loc != "/?err=email" {
		t.Fatalf("bad email redirect: %q", loc)
	}
	if body := do(http.MethodGet, "/?err=email", nil).Body.String(); !strings.Contains(body, "Enter a valid email address.") {
		t.Error("home page should show the invalid email message")
	}

	// Onboarding requires a session.
	if loc := do(http.MethodGet, "/onboarding", nil).Header().Get("Location"); loc != "/?err=signin" {
		t.Fatalf("onboarding without session: %q", loc)
	}

	// Start sign-up.
	rec = do(http.MethodPost, "/auth/start", url.Values{"email": {" Owner@Example.com "}})
	if loc := rec.Header().Get("Location"); loc != "/auth/check-email?email=owner%40example.com" {
		t.Fatalf("start redirect: %q", loc)
	}
	if body := do(http.MethodGet, "/auth/check-email?email=owner%40example.com", nil).Body.String(); !strings.Contains(body, "owner@example.com") {
		t.Error("check-email page should show the address")
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("want 1 email, got %d", len(mailer.sent))
	}
	body := mailer.sent[0].Body
	i := strings.Index(body, "https://app.test/auth/verify?token=")
	if i < 0 {
		t.Fatalf("email missing link:\n%s", body)
	}
	link := strings.Fields(body[i:])[0]
	token := strings.TrimPrefix(link, "https://app.test/auth/verify?token=")

	// Opening the link shows a confirm button and does not use the token.
	rec = do(http.MethodGet, "/auth/verify?token="+token, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="`+token+`"`) {
		t.Fatalf("confirm page: %d\n%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Error("confirm page must not leak the token in Referer")
	}

	// Confirming signs in and sends a new user to workspace setup.
	rec = do(http.MethodPost, "/auth/verify", url.Values{"token": {token}})
	if loc := rec.Header().Get("Location"); loc != "/onboarding" {
		t.Fatalf("verify redirect: %d %q", rec.Code, loc)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == handlers.SessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie: %+v", cookie)
	}

	// The link works only once.
	reuse := do(http.MethodPost, "/auth/verify", url.Values{"token": {token}})
	if reuse.Code != http.StatusBadRequest || !strings.Contains(reuse.Body.String(), "already used.") {
		t.Fatalf("reused link: %d", reuse.Code)
	}

	rec = do(http.MethodGet, "/onboarding", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Set up your workspace") ||
		!strings.Contains(rec.Body.String(), "owner@example.com") {
		t.Fatalf("setup page: %d\n%s", rec.Code, rec.Body.String())
	}

	// Invalid form re-renders with field errors and keeps values.
	rec = do(http.MethodPost, "/onboarding", url.Values{"fullName": {"Jane Doe"}, "businessName": {""}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid setup: %d", rec.Code)
	}
	for _, want := range []string{"Enter your business name.", `value="Jane Doe"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("invalid setup page missing %q", want)
		}
	}
	// Business type, team size and state are optional.
	if strings.Contains(rec.Body.String(), "Choose a business type.") {
		t.Error("business type should be optional")
	}

	valid := url.Values{
		"fullName": {"Jane Doe"}, "businessName": {"Doe's Deli"},
		"industry": {"Retail"}, "teamSize": {"2–10"}, "state": {"Texas"},
	}
	rec = do(http.MethodPost, "/onboarding", valid)
	if loc := rec.Header().Get("Location"); loc != handlers.BusinessSetupPath {
		t.Fatalf("create workspace: %d %q\n%s", rec.Code, loc, rec.Body.String())
	}

	var name, role, fullName string
	if err := pool.QueryRow(ctx, `
		SELECT w.name, m.role, u.full_name FROM workspaces w
		JOIN workspace_members m ON m.workspace_id = w.id
		JOIN users u ON u.id = m.user_id WHERE u.email = 'owner@example.com'
	`).Scan(&name, &role, &fullName); err != nil {
		t.Fatal(err)
	}
	if name != "Doe's Deli" || role != "owner" || fullName != "Jane Doe" {
		t.Fatalf("stored: name=%q role=%q fullName=%q", name, role, fullName)
	}

	// Onboarded users skip setup; a second submit creates nothing.
	if loc := do(http.MethodGet, "/onboarding", nil).Header().Get("Location"); loc != "/dashboard" {
		t.Fatalf("onboarded GET: %q", loc)
	}
	do(http.MethodPost, "/onboarding", valid)
	var n int
	pool.QueryRow(ctx, "SELECT count(*) FROM workspaces").Scan(&n)
	if n != 1 {
		t.Fatalf("want 1 workspace, got %d", n)
	}

	// Sign out ends the session.
	if loc := do(http.MethodPost, "/auth/logout", nil).Header().Get("Location"); loc != "/?msg=signedout" {
		t.Fatalf("logout: %q", loc)
	}
	if loc := do(http.MethodGet, "/onboarding", nil).Header().Get("Location"); loc != "/?err=signin" {
		t.Fatalf("after logout: %q", loc)
	}
}

// Without a database or BASE_URL, sign-up fails politely instead of erroring.
func TestOnboardingUnavailable(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	h := handlers.NewOnboardingHandler(r, nil, "", false)

	form := url.Values{"email": {"a@example.com"}}
	req := httptest.NewRequest(http.MethodPost, "/auth/start", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if loc := rec.Header().Get("Location"); loc != "/?err=unavailable" {
		t.Fatalf("no DB: %q", loc)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/verify", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Get a new link") {
		t.Fatalf("verify without token: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/check-email?email=a%40example.com", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Check your email") {
		t.Fatalf("check-email: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/onboarding", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /onboarding: %d", rec.Code)
	}
}
