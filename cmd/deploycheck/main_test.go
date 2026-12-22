package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func site(t *testing.T, ready bool) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if !ready {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`AumKeeper <form action="/auth/start">`))
	})
	mux.HandleFunc("GET /features/orders", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("AumKeeper")) })
	mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("aumkeeper_session"); err != nil || (c.Value != "good" && c.Value != "other" && c.Value != "admin") {
			http.Redirect(w, r, "/?err=signin", http.StatusSeeOther)
			return
		}
		w.Write([]byte(`<form action="/auth/logout">`))
	})
	mux.HandleFunc("GET /admin/prospects", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("aumkeeper_session")
		switch {
		case err != nil || (c.Value != "good" && c.Value != "other" && c.Value != "admin"):
			http.Redirect(w, r, "/?err=signin", http.StatusSeeOther)
		case c.Value != "admin":
			http.NotFound(w, r)
		default:
			w.Write([]byte(`<h1>Unclaimed businesses</h1>`))
		}
	})
	// Live stores; every other shop address is the not-found page, which
	// never carries a store's marker (#1198). "quiet-store" has its search
	// form hidden in Store Studio. "not-a-store" answers 200 with a page
	// that is not a store page, as a release that serves the wrong page
	// would.
	mux.HandleFunc("GET /shop/{slug}", func(w http.ResponseWriter, r *http.Request) {
		switch slug := r.PathValue("slug"); slug {
		case "broken-store":
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
		case "harbor-glass":
			w.Write([]byte(`<main class="commerce-page" data-aum-store="harbor-glass"><form class="shop-search" method="get" action="/shop/harbor-glass">`))
		case "quiet-store":
			w.Write([]byte(`<main class="commerce-page" data-aum-store="quiet-store"><h2 id="products-heading">Products</h2>`))
		case "not-a-store":
			w.Write([]byte(`<h1>AumKeeper</h1><p>Run your shop.</p><form class="shop-search" method="get" action="/shop/not-a-store">`))
		default:
			http.Error(w, "We couldn't find this store", http.StatusNotFound)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSmokeExitCodes(t *testing.T) {
	healthy, down := site(t, true), site(t, false)
	cases := []struct {
		name string
		args []string
		env  map[string]string
		want int
	}{
		{"all pass", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "good"}, exitOK},
		{"public only without a session", []string{"smoke", "-base", healthy, "-attempts", "1"}, nil, exitOK},
		{"database down", []string{"smoke", "-base", down, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "good"}, exitFailed},
		{"stale session only", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "stale"}, exitSessionRejected},
		{"preflight ok", []string{"smoke", "-base", healthy, "-only", "signed-in"}, map[string]string{"SMOKE_SESSION": "good"}, exitOK},
		{"preflight no session", []string{"smoke", "-base", healthy, "-only", "signed-in"}, nil, exitSessionRejected},
		{"admin passes", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "good", "SMOKE_ADMIN_SESSION": "admin"}, exitOK},
		{"admin session not staff blocks", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "good", "SMOKE_ADMIN_SESSION": "other"}, exitFailed},
		{"merchant session that is staff blocks", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "admin"}, exitFailed},
		{"one session for both refused", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "good", "SMOKE_ADMIN_SESSION": "good"}, exitUsage},
		{"preflight one session for both refused", []string{"smoke", "-base", healthy, "-only", "signed-in"}, map[string]string{"SMOKE_SESSION": "admin", "SMOKE_ADMIN_SESSION": "admin"}, exitUsage},
		{"stale admin session only", []string{"smoke", "-base", healthy, "-attempts", "1"}, map[string]string{"SMOKE_SESSION": "good", "SMOKE_ADMIN_SESSION": "stale"}, exitSessionRejected},
		{"preflight with admin", []string{"smoke", "-base", healthy, "-only", "signed-in"}, map[string]string{"SMOKE_SESSION": "good", "SMOKE_ADMIN_SESSION": "admin"}, exitOK},
		{"drill always fails", []string{"smoke", "-base", healthy, "-attempts", "1", "-drill"}, nil, exitFailed},
		{"plain http elsewhere refused", []string{"smoke", "-base", "http://aumkeeper.com"}, nil, exitUsage},
		{"path refused", []string{"smoke", "-base", "https://aumkeeper.com/x"}, nil, exitUsage},
		{"unknown command", []string{"deploy"}, nil, exitUsage},
	}
	for _, c := range cases {
		var out, errOut strings.Builder
		if got := run(c.args, strings.NewReader(""), &out, &errOut, env(c.env)); got != c.want {
			t.Errorf("%s: exit %d, want %d\n%s%s", c.name, got, c.want, out.String(), errOut.String())
		}
		if strings.Contains(out.String()+errOut.String(), "good") {
			t.Errorf("%s: printed the session", c.name)
		}
	}
}

// TestMissingSessionsAreUnverified: a check whose session secret is not set
// is reported UNVERIFIED and named on a NOT VERIFIED line, never as PASS.
func TestMissingSessionsAreUnverified(t *testing.T) {
	healthy := site(t, true)
	cases := []struct {
		name       string
		env        map[string]string
		unverified []string
		passed     []string
	}{
		{"no sessions", nil,
			[]string{"signed-in dashboard", "signed-in merchant kept out of admin prospects", "signed-in admin prospects", "live store page"}, []string{"unknown store is not found"}},
		{"merchant only", map[string]string{"SMOKE_SESSION": "good"},
			[]string{"signed-in admin prospects", "live store page"}, []string{"signed-in dashboard", "signed-in merchant kept out of admin prospects"}},
		{"both and a store", map[string]string{"SMOKE_SESSION": "good", "SMOKE_ADMIN_SESSION": "admin", "SMOKE_STORE_SLUG": "harbor-glass"},
			nil, []string{"signed-in dashboard", "signed-in merchant kept out of admin prospects", "signed-in admin prospects", "live store page", "unknown store is not found"}},
	}
	for _, c := range cases {
		var out, errOut strings.Builder
		if got := run([]string{"smoke", "-base", healthy, "-attempts", "1"}, strings.NewReader(""), &out, &errOut, env(c.env)); got != exitOK {
			t.Fatalf("%s: exit %d\n%s%s", c.name, got, out.String(), errOut.String())
		}
		text := out.String()
		for _, name := range c.unverified {
			if !strings.Contains(text, "UNVERIFIED "+name+" ") {
				t.Errorf("%s: %q not reported UNVERIFIED:\n%s", c.name, name, text)
			}
			if strings.Contains(text, "PASS "+name+" ") {
				t.Errorf("%s: %q reported PASS without a session:\n%s", c.name, name, text)
			}
		}
		for _, name := range c.passed {
			if !strings.Contains(text, "PASS "+name+" ") || strings.Contains(text, "UNVERIFIED "+name+" ") {
				t.Errorf("%s: %q should have run and passed:\n%s", c.name, name, text)
			}
		}
		if hasNote := strings.Contains(text, "NOT VERIFIED:"); hasNote != (len(c.unverified) > 0) {
			t.Errorf("%s: NOT VERIFIED line present=%t:\n%s", c.name, hasNote, text)
		}
	}
}

func TestLiveImageAndPlan(t *testing.T) {
	var out strings.Builder
	releases := `[{"Version":7,"Status":"complete","ImageRef":"registry.fly.io/app:git-abcdef1"},{"Version":8,"Status":"failed","ImageRef":"registry.fly.io/app:git-1234567"}]`
	if code := run([]string{"live-image"}, strings.NewReader(releases), &out, &out, env(nil)); code != exitOK {
		t.Fatalf("live-image exit %d: %s", code, out.String())
	}
	if want := "image=registry.fly.io/app:git-abcdef1\ncommit=abcdef1\nversion=7\n"; out.String() != want {
		t.Fatalf("live-image: %q", out.String())
	}

	dir := t.TempDir()
	clean := filepath.Join(dir, "clean.txt")
	os.WriteFile(clean, []byte("api/handlers/home.go\n"), 0o600)
	migr := filepath.Join(dir, "migr.txt")
	os.WriteFile(migr, []byte("db/migrations/202612150100_x.up.sql\ndb/migrations/202612150100_x.down.sql\n"), 0o600)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"plan-rollback", "-image", "img:git-abcdef1", "-commit", "abcdef1", "-added", clean}, "automatic=true\n"},
		{[]string{"plan-rollback", "-image", "img:git-abcdef1", "-commit", "abcdef1", "-added", migr}, "automatic=false\n"},
		{[]string{"plan-rollback", "-image", "img:git-abcdef1", "-commit", "abcdef1"}, "automatic=false\n"},
		{[]string{"plan-rollback", "-image", "img", "-commit", "", "-added", clean}, "automatic=false\n"},
	} {
		out.Reset()
		if code := run(c.args, strings.NewReader(""), &out, &out, env(nil)); code != exitOK || !strings.HasPrefix(out.String(), c.want) {
			t.Errorf("%v: exit %d %q", c.args, code, out.String())
		}
	}
}

func TestAlertNeedsConfiguration(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("APP_ENV", "")
	var out strings.Builder
	if code := run([]string{"alert", "-subject", "x"}, strings.NewReader("body"), &out, &out, env(map[string]string{"ALERT_EMAILS": "a@example.test"})); code != exitFailed {
		t.Fatalf("exit %d without SMTP", code)
	}
	if code := run([]string{"alert"}, strings.NewReader(""), &out, &out, env(nil)); code != exitUsage {
		t.Fatalf("exit %d without a subject", code)
	}
}

// TestStoreSmoke (#1198): a live store that breaks fails the smoke check, so
// the deploy is rolled back, and so does a 200 page that is not a store page.
// A store whose owner hid its search form in Store Studio still passes. One
// that answers 404 may have been hidden by its owner between the precheck
// and this check, so it is reported as unverified and never rolls back. A bad SMOKE_STORE_SLUG is refused rather
// than silently checking nothing.
func TestStoreSmoke(t *testing.T) {
	healthy := site(t, true)
	for _, c := range []struct {
		slug string
		want int
	}{{"harbor-glass", exitOK}, {"quiet-store", exitOK}, {"broken-store", exitFailed}, {"not-a-store", exitFailed}, {"hidden-store", exitOK}, {"Bad Slug/../x", exitUsage}} {
		var out, errOut strings.Builder
		got := run([]string{"smoke", "-base", healthy, "-attempts", "1"}, strings.NewReader(""), &out, &errOut, env(map[string]string{"SMOKE_STORE_SLUG": c.slug}))
		if got != c.want {
			t.Errorf("SMOKE_STORE_SLUG=%q: exit %d, want %d\n%s%s", c.slug, got, c.want, out.String(), errOut.String())
		}
		if c.slug == "hidden-store" && (!strings.Contains(out.String(), "UNVERIFIED live store page (GET /shop/hidden-store): 404") ||
			!strings.Contains(out.String(), "live store page (404, check by hand)") || strings.Contains(out.String(), "PASS live store page")) {
			t.Errorf("a hidden store must be reported as unverified, never passed:\n%s", out.String())
		}
	}
}

// The workflow must pick the variable's name by environment and then read it.
// "production && vars.A || vars.B" reads staging's store when A is empty.
func TestWorkflowNeverFallsBackToTheStagingStore(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/deploy-fly.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "STORE_SLUG_SETTING: ${{ vars[inputs.environment == 'production' && 'SMOKE_STORE_SLUG' || 'STAGING_SMOKE_STORE_SLUG'] }}") {
		t.Error("STORE_SLUG_SETTING must choose the variable name first")
	}
	if strings.Contains(string(b), "vars.SMOKE_STORE_SLUG ||") {
		t.Error("an unset production store must not fall back to staging's")
	}
}

// TestStoreOnlyPrecheck (#1198): the workflow runs "-only store" on the live
// release before deploying. A store that is already down there (its owner
// made it private) fails this precheck, so the deploy skips the store check
// instead of rolling back a good release.
func TestStoreOnlyPrecheck(t *testing.T) {
	healthy := site(t, true)
	for _, c := range []struct {
		slug string
		want int
	}{{"harbor-glass", exitOK}, {"quiet-store", exitOK}, {"not-a-store", exitFailed}, {"made-private", exitFailed}, {"", exitUsage}} {
		var out, errOut strings.Builder
		got := run([]string{"smoke", "-base", healthy, "-attempts", "1", "-only", "store"}, strings.NewReader(""), &out, &errOut, env(map[string]string{"SMOKE_STORE_SLUG": c.slug}))
		if got != c.want {
			t.Errorf("-only store with %q: exit %d, want %d\n%s%s", c.slug, got, c.want, out.String(), errOut.String())
		}
		if c.slug == "harbor-glass" && strings.Contains(out.String(), "readiness") {
			t.Error("-only store ran checks other than the store")
		}
	}
}
