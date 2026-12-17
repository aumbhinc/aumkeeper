package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/smoke"
)

// The post-deploy smoke checks (#613) pass against the real app with a real
// session, and catch the failures that must trigger a rollback: no
// database, and a session the app no longer accepts.
func TestDeploySmokeAgainstApp(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_deploy_smoke")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// Dedicated test identities only: an ordinary owner, and a staff
	// account listed in ADMIN_EMAILS for the admin page.
	t.Setenv("ADMIN_EMAILS", "smoke-admin@example.test")
	owner := newAccount(t, ctx, pool, "smoke-owner@example.test")
	staff := newAccount(t, ctx, pool, "smoke-admin@example.test")
	token := strings.Repeat("s", 40) + "613"
	accounts := repository.NewAccountRepository(repository.New(pool))
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	adminToken := strings.Repeat("a", 40) + "613"
	if err := accounts.CreateSession(ctx, staff.User.ID, scheduleTokenHash(adminToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	templates := loadTemplates(t)
	srv := httptest.NewServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), pool), false))
	defer srv.Close()
	checks := append(append(append([]smoke.Check(nil), smoke.Public...), smoke.SignedIn...), smoke.AdminSignedIn...)

	admin := adminToken
	run := func(base, session string) []smoke.Result {
		t.Helper()
		r := &smoke.Runner{BaseURL: base, Session: session, AdminSession: admin, Attempts: 1, Delay: time.Millisecond}
		results, err := r.Run(ctx, checks)
		if err != nil {
			t.Fatal(err)
		}
		return results
	}

	t.Run("healthy release passes", func(t *testing.T) {
		results := run(srv.URL, token)
		var out strings.Builder
		smoke.Report(&out, results)
		if smoke.Failed(results) {
			t.Fatalf("smoke failed against a healthy app:\n%s", out.String())
		}
		if strings.Contains(out.String(), token) || strings.Contains(out.String(), adminToken) {
			t.Error("the report must never print a session")
		}
	})

	t.Run("a signed-in account that is not staff fails the admin check", func(t *testing.T) {
		admin = token
		defer func() { admin = adminToken }()
		results := run(srv.URL, token)
		last := results[len(results)-1]
		if last.Check.Path != "/admin/prospects" || last.Err == nil || errors.Is(last.Err, smoke.ErrSessionRejected) {
			t.Fatalf("admin check with an owner session: %+v, want a hard failure", last)
		}
	})

	t.Run("unknown session is reported as rejected", func(t *testing.T) {
		results := run(srv.URL, strings.Repeat("x", 43))
		for _, res := range results {
			switch {
			case res.Check.SignedIn && !res.Check.Admin:
				if !errors.Is(res.Err, smoke.ErrSessionRejected) {
					t.Errorf("%s: got %v, want ErrSessionRejected", res.Check.Name, res.Err)
				}
			case res.Err != nil:
				t.Errorf("%s: %v", res.Check.Name, res.Err)
			}
		}
	})

	t.Run("a merchant session that is staff fails the merchant check", func(t *testing.T) {
		results := run(srv.URL, adminToken)
		for _, res := range results {
			if res.Check.Name == "signed-in merchant kept out of admin prospects" {
				if res.Err == nil || errors.Is(res.Err, smoke.ErrSessionRejected) || res.Status != 200 {
					t.Fatalf("merchant check with a staff session: %+v, want a hard failure on a 200", res)
				}
				return
			}
		}
		t.Fatal("merchant check did not run")
	})

	t.Run("unknown admin session is reported as rejected", func(t *testing.T) {
		admin = strings.Repeat("y", 43)
		defer func() { admin = adminToken }()
		results := run(srv.URL, token)
		if last := results[len(results)-1]; !errors.Is(last.Err, smoke.ErrSessionRejected) {
			t.Fatalf("admin check: got %v, want ErrSessionRejected", last.Err)
		}
	})

	t.Run("app without its database fails", func(t *testing.T) {
		down := httptest.NewServer(secureHandler(buildRoutes(render.NewRenderer(templates, false), nil), false))
		defer down.Close()
		results := run(down.URL, token)
		if !smoke.Failed(results) {
			t.Fatal("smoke passed with no database")
		}
		if results[0].Check.Path != "/readyz" || results[0].Err == nil {
			t.Errorf("readiness should fail first, got %+v", results[0])
		}
	})
}
