package smoke

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fakeApp(t *testing.T, readyFailures int32) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var readyCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if readyCalls.Add(1) <= readyFailures {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<title>AumKeeper</title><form method="POST" action="/auth/start"></form>`))
	})
	mux.HandleFunc("GET /features/orders", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`AumKeeper orders`))
	})
	mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(SessionCookie); err != nil || (c.Value != "good" && c.Value != "admin") {
			http.Redirect(w, r, "/?err=signin", http.StatusSeeOther)
			return
		}
		w.Write([]byte(`<form method="POST" action="/auth/logout">`))
	})
	mux.HandleFunc("GET /admin/prospects", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(SessionCookie)
		switch {
		case err != nil || (c.Value != "good" && c.Value != "admin"):
			http.Redirect(w, r, "/?err=signin", http.StatusSeeOther)
		case c.Value != "admin":
			http.NotFound(w, r) // signed in, not staff
		default:
			w.Write([]byte(`<h1>Unclaimed businesses</h1>`))
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &readyCalls
}

func all() []Check { return append(append([]Check(nil), Public...), SignedIn...) }

func TestRunPasses(t *testing.T) {
	srv, _ := fakeApp(t, 0)
	r := &Runner{BaseURL: srv.URL + "/", Session: "good", Attempts: 1}
	results, err := r.Run(context.Background(), all())
	if err != nil {
		t.Fatal(err)
	}
	if Failed(results) {
		var b strings.Builder
		Report(&b, results)
		t.Fatalf("want pass:\n%s", b.String())
	}
	if len(results) != len(Public)+len(SignedIn) {
		t.Fatalf("got %d results", len(results))
	}
}

func TestRunRetriesUntilReady(t *testing.T) {
	srv, calls := fakeApp(t, 2)
	r := &Runner{BaseURL: srv.URL, Attempts: 3, Delay: time.Millisecond}
	results, err := r.Run(context.Background(), Public[:1])
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Err != nil || results[0].Attempts != 3 || calls.Load() != 3 {
		t.Fatalf("got %+v after %d calls", results[0], calls.Load())
	}

	srv, _ = fakeApp(t, 5)
	r = &Runner{BaseURL: srv.URL, Attempts: 2, Delay: time.Millisecond}
	results, _ = r.Run(context.Background(), Public[:1])
	if results[0].Err == nil || results[0].Status != http.StatusServiceUnavailable {
		t.Fatalf("readiness that never recovers must fail, got %+v", results[0])
	}
}

func TestRejectedSessionIsNotRetriedOrFollowed(t *testing.T) {
	srv, _ := fakeApp(t, 0)
	r := &Runner{BaseURL: srv.URL, Session: "stale", Attempts: 3, Delay: time.Millisecond}
	results, err := r.Run(context.Background(), SignedIn)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(results[0].Err, ErrSessionRejected) || results[0].Attempts != 1 || results[0].Status != http.StatusSeeOther {
		t.Fatalf("got %+v", results[0])
	}
}

func TestSignedInNeedsSession(t *testing.T) {
	r := &Runner{BaseURL: "https://example.test"}
	if _, err := r.Run(context.Background(), SignedIn); err == nil {
		t.Fatal("want an error without a session")
	}
	if _, err := (&Runner{BaseURL: "example.test"}).Run(context.Background(), Public); err == nil {
		t.Fatal("want an error for a relative base URL")
	}
}

func TestMissingTextFails(t *testing.T) {
	srv, _ := fakeApp(t, 0)
	r := &Runner{BaseURL: srv.URL, Attempts: 1}
	results, _ := r.Run(context.Background(), []Check{{Name: "home", Path: "/", Want: "not on the page"}})
	if results[0].Err == nil || !strings.Contains(results[0].Err.Error(), "does not contain") {
		t.Fatalf("got %+v", results[0])
	}
}

func TestReportNeverPrintsSession(t *testing.T) {
	srv, _ := fakeApp(t, 0)
	r := &Runner{BaseURL: srv.URL, Session: "secret-session-value", Attempts: 1}
	results, _ := r.Run(context.Background(), SignedIn)
	var b strings.Builder
	Report(&b, results)
	if strings.Contains(b.String(), "secret-session-value") || !strings.Contains(b.String(), "FAIL signed-in dashboard") {
		t.Fatalf("report: %q", b.String())
	}
}

func TestLiveImage(t *testing.T) {
	data := []byte(`[
		{"Version": 41, "Status": "complete", "ImageRef": "registry.fly.io/app:git-1d6ddac@sha256:aa"},
		{"Version": 43, "Status": "failed", "ImageRef": "registry.fly.io/app:git-bad0000"},
		{"Version": 42, "Status": "complete", "ImageRef": "registry.fly.io/app:git-c5d33ae0123456789abcdef0123456789abcdef"},
		{"Version": 44, "Status": "running", "ImageRef": "registry.fly.io/app:git-0000000"},
		{"Version": 45, "Status": "complete", "ImageRef": ""}
	]`)
	rel, err := LiveImage(data)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != 42 || CommitFromImage(rel.ImageRef) != "c5d33ae0123456789abcdef0123456789abcdef" {
		t.Fatalf("got %+v", rel)
	}
	if _, err := LiveImage([]byte(`[{"Version": 1, "Status": "failed", "ImageRef": "x"}]`)); err == nil {
		t.Fatal("want an error with no completed release")
	}
	if _, err := LiveImage([]byte(`not json`)); err == nil {
		t.Fatal("want an error for bad JSON")
	}
}

func TestCommitFromImage(t *testing.T) {
	for ref, want := range map[string]string{
		"registry.fly.io/app:git-1d6ddac":                  "1d6ddac",
		"registry.fly.io/app:git-1d6ddac@sha256:0123abcd":  "1d6ddac",
		"registry.fly.io/app:deployment-01HZX5J8Q9":        "",
		"registry.fly.io/app:git-XYZ":                      "",
		"registry.fly.io/app:git-1d6ddac; rm -rf /":        "",
		"registry.fly.io/app@sha256:0123abcd0123abcd01234": "",
	} {
		if got := CommitFromImage(ref); got != want {
			t.Errorf("CommitFromImage(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestPlanRollback(t *testing.T) {
	img := "registry.fly.io/app:git-1d6ddac"
	cases := []struct {
		name      string
		image     string
		commit    string
		added     []string
		diffOK    bool
		automatic bool
	}{
		{"no migrations", img, "1d6ddac", []string{"api/handlers/x.go", "db/migrations/README.md", ""}, true, true},
		{"new migration", img, "1d6ddac", []string{"db/migrations/202612150100_x.up.sql", "db/migrations/202612150100_x.down.sql"}, true, false},
		{"unknown image", "", "1d6ddac", nil, true, false},
		{"unlabelled image", img, "", nil, true, false},
		{"diff unknown", img, "1d6ddac", nil, false, false},
	}
	for _, c := range cases {
		p := PlanRollback(c.image, c.commit, c.added, c.diffOK)
		if p.Automatic != c.automatic || p.Reason == "" {
			t.Errorf("%s: got %+v", c.name, p)
		}
	}
	p := PlanRollback(img, "1d6ddac", []string{"db/migrations/202612150100_x.up.sql"}, true)
	if len(p.Migrations) != 1 || p.Migrations[0] != "db/migrations/202612150100_x.up.sql" {
		t.Errorf("migrations: %v", p.Migrations)
	}
}

// The admin check uses the admin session, never the owner's, and a valid
// session that is not staff fails it (404), unlike an expired one.
func TestAdminCheck(t *testing.T) {
	srv, _ := fakeApp(t, 0)
	ctx := context.Background()
	if _, err := (&Runner{BaseURL: srv.URL, Session: "admin"}).Run(ctx, AdminSignedIn); err == nil {
		t.Fatal("an admin check ran without an admin session")
	}
	run := func(session, admin string) []Result {
		t.Helper()
		r := &Runner{BaseURL: srv.URL, Session: session, AdminSession: admin, Attempts: 1}
		results, err := r.Run(ctx, append(append([]Check(nil), SignedIn...), AdminSignedIn...))
		if err != nil {
			t.Fatal(err)
		}
		return results
	}
	if results := run("good", "admin"); Failed(results) {
		t.Fatalf("owner and admin sessions: %+v", results)
	}
	last := len(SignedIn) // index of the admin check
	notStaff := run("good", "good")
	if notStaff[0].Err != nil || notStaff[last].Err == nil || errors.Is(notStaff[last].Err, ErrSessionRejected) {
		t.Fatalf("a signed-in non-admin must fail the admin check outright: %+v", notStaff)
	}
	if expired := run("good", "stale"); !errors.Is(expired[last].Err, ErrSessionRejected) {
		t.Fatalf("an expired admin session: %v, want ErrSessionRejected", expired[last].Err)
	}
	// The merchant account must not be staff: if it can open the staff
	// page, the merchant check fails outright.
	staffMerchant := run("admin", "admin")
	if staffMerchant[0].Err != nil || staffMerchant[1].Err == nil || errors.Is(staffMerchant[1].Err, ErrSessionRejected) {
		t.Fatalf("a merchant session that is staff must fail: %+v", staffMerchant)
	}
	var b strings.Builder
	Report(&b, run("good", "admin-secret-value"))
	if strings.Contains(b.String(), "admin-secret-value") {
		t.Fatalf("report printed the admin session: %q", b.String())
	}
}
