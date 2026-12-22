package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC)

type fakeGitHub struct {
	mu       sync.Mutex
	uptime   []map[string]any
	ci       []map[string]any
	open     []map[string]any
	created  []map[string]any
	comments []string
	compare  map[string]any            // overrides fields of the comparison
	commit   func(sha string) []string // files of one commit; nil files answer 500
}

func fileList(names ...string) []map[string]any {
	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]any{"filename": n})
	}
	return out
}

func (f *fakeGitHub) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("missing token on %s", r.URL.Path)
		}
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/workflows/uptime.yml/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": f.uptime})
		case strings.HasSuffix(p, "/workflows/ci.yml/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": f.ci})
		case strings.Contains(p, "/compare/"):
			if !strings.HasSuffix(p, "/compare/good1111...bad22222") {
				t.Errorf("compare path %s", p)
			}
			cmp := map[string]any{
				"status": "ahead", "total_commits": 1,
				"commits": []map[string]any{{"sha": "c1c1c1c1c1", "commit": map[string]any{"message": "Change pickup (#77)\n\nbody", "author": map[string]any{"name": "agent"}}}},
				"files":   []map[string]any{{"filename": "api/handlers/pickup.go"}, {"filename": "api/handlers/pickup_test.go"}},
			}
			for k, v := range f.compare {
				cmp[k] = v
			}
			_ = json.NewEncoder(w).Encode(cmp)
		case strings.Contains(p, "/commits/"):
			files := []string{"api/handlers/pickup.go"}
			if f.commit != nil {
				if files = f.commit(path.Base(p)); files == nil {
					http.Error(w, "down", http.StatusInternalServerError)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": fileList(files...)})
		case p == "/repos/aumbhinc/aumkeeper/issues" && r.Method == "GET":
			if r.URL.Query().Get("creator") != "github-actions[bot]" {
				t.Errorf("creator filter %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(f.open)
		case p == "/repos/aumbhinc/aumkeeper/issues" && r.Method == "POST":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.created = append(f.created, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 900})
		case strings.HasSuffix(p, "/comments") && r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			f.comments = append(f.comments, string(b))
			w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			http.NotFound(w, r)
		}
	})
}

func ts(min int) string { return now.Add(time.Duration(min) * time.Minute).Format(time.RFC3339) }

func setup(t *testing.T) (*fakeGitHub, func(args ...string) (int, string, string)) {
	f := &fakeGitHub{
		uptime: []map[string]any{
			{"conclusion": "success", "created_at": ts(-60)},
			{"conclusion": "failure", "created_at": ts(-10)},
		},
		ci: []map[string]any{
			{"conclusion": "success", "event": "push", "head_sha": "good1111", "updated_at": ts(-120)},
			{"conclusion": "success", "event": "push", "head_sha": "bad22222", "updated_at": ts(-30)},
			{"conclusion": "failure", "event": "push", "head_sha": "broken", "updated_at": ts(-20)},
			{"conclusion": "success", "event": "pull_request", "head_sha": "prsha", "updated_at": ts(-25)},
		},
	}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	env := map[string]string{"GITHUB_API_URL": srv.URL, "GITHUB_TOKEN": "tok", "GITHUB_REPOSITORY": "aumbhinc/aumkeeper"}
	return f, func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(args, &out, &errb, func(k string) string { return env[k] }, srv.Client(), func() time.Time { return now })
		return code, out.String(), errb.String()
	}
}

func TestProbeFilesOneIssueForARegression(t *testing.T) {
	f, run := setup(t)
	code, out, errs := run("probe", "-current-failed", "-critical", "-run-url", "https://example/run/1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(out, "verdict=regression") || !strings.Contains(out, "issue=900") || !strings.Contains(out, "new=true") || !strings.Contains(out, "critical=true") {
		t.Fatalf("out=%s", out)
	}
	if len(f.created) != 1 {
		t.Fatalf("created %d", len(f.created))
	}
	body := f.created[0]["body"].(string)
	for _, want := range []string{"`good1111` (good) → `bad22222` (failing)", "`c1c1c1c1` #77 Change pickup", "api/handlers/pickup.go", "candidate rollback", "https://example/run/1"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q\n%s", want, body)
		}
	}
	if title := f.created[0]["title"].(string); !strings.HasPrefix(title, "P0 Regression") {
		t.Errorf("title %q", title)
	}
}

func TestProbeCommentsOnTheOpenIssueInsteadOfDuplicating(t *testing.T) {
	f, run := setup(t)
	_, _, _ = run("probe", "-current-failed", "-dry-run") // warm-up: dry run files nothing
	if len(f.created) != 0 {
		t.Fatal("dry run filed an issue")
	}
	code, _, _ := run("probe", "-current-failed")
	if code != 0 || len(f.created) != 1 {
		t.Fatalf("first run: code %d, created %d", code, len(f.created))
	}
	f.open = []map[string]any{{"number": 900, "body": f.created[0]["body"]}}
	code, out, _ := run("probe", "-current-failed")
	if code != 0 || len(f.created) != 1 || len(f.comments) != 1 || !strings.Contains(out, "new=false") {
		t.Fatalf("second run: code %d created %d comments %d out %s", code, len(f.created), len(f.comments), out)
	}
}

func TestProbeDoesNotFileWithoutABaselineOrForOneBlip(t *testing.T) {
	f, run := setup(t)
	f.uptime = []map[string]any{{"conclusion": "failure", "created_at": ts(-10)}}
	if _, out, _ := run("probe", "-current-failed"); !strings.Contains(out, "verdict=no-baseline") {
		t.Fatalf("out %s", out)
	}
	f.uptime = []map[string]any{{"conclusion": "success", "created_at": ts(-10)}}
	if _, out, _ := run("probe", "-current-failed"); !strings.Contains(out, "verdict=unconfirmed") {
		t.Fatalf("out %s", out)
	}
	if len(f.created) != 0 {
		t.Fatal("filed an issue for a non-regression")
	}
}

func TestProbeSameReleaseBlamesNoCommit(t *testing.T) {
	f, run := setup(t)
	f.uptime = []map[string]any{{"conclusion": "success", "created_at": ts(-15)}, {"conclusion": "failure", "created_at": ts(-10)}}
	code, _, errs := run("probe", "-current-failed", "-dry-run")
	if code != 0 || !strings.Contains(errs, "Do not roll back") || strings.Contains(errs, "Most likely suspects") {
		t.Fatalf("code %d\n%s", code, errs)
	}
	_ = f
}

// Review of #1220: when the deploy history doesn't reach the last good
// probe, the report must not claim "same release" or offer a rollback to an
// empty image.
func TestProbeWithoutDeployHistoryNamesNoReleaseAndNoRollback(t *testing.T) {
	f, run := setup(t)
	f.uptime = []map[string]any{{"conclusion": "success", "created_at": ts(-200)}, {"conclusion": "failure", "created_at": ts(-10)}}
	code, out, errs := run("probe", "-current-failed", "-dry-run")
	if code != 0 || !strings.Contains(out, "verdict=regression") {
		t.Fatalf("code %d out %s\n%s", code, out, errs)
	}
	if !strings.Contains(errs, "`unknown` (good)") {
		t.Errorf("the good release should read unknown:\n%s", errs)
	}
	if !strings.Contains(errs, "Release window unknown") {
		t.Errorf("missing the unknown-window recommendation:\n%s", errs)
	}
	for _, bad := range []string{"Do not roll back", "candidate rollback", "git-`", "git- "} {
		if strings.Contains(errs, bad) {
			t.Errorf("report contains %q:\n%s", bad, errs)
		}
	}
}

// Second review of #1220: GitHub cuts a comparison off at 300 files, so a
// migration can be missing from it. A migration seen in any commit counts,
// and no rollback is offered when the evidence has a gap.
func TestProbeOffersNoRollbackUnlessEveryFileWasSeen(t *testing.T) {
	many := make([]string, 300)
	for i := range many {
		many[i] = fmt.Sprintf("api/handlers/file%03d.go", i)
	}
	code := []string{"api/handlers/pickup.go"}
	commits := make([]map[string]any, 31)
	for i := range commits {
		commits[i] = map[string]any{"sha": fmt.Sprintf("c%09d", i), "commit": map[string]any{"message": "Change"}}
	}
	const migration, unknown = "NOT automatic", "unknown whether migrations ran"
	for name, tc := range map[string]struct {
		compare map[string]any
		commit  func(string) []string
		want    string
	}{
		"capped comparison, migration in a commit": {
			map[string]any{"files": fileList(many...)},
			func(string) []string { return []string{"db/migrations/202612200101_x.up.sql"} }, migration},
		"migration added and removed inside the window": {
			nil, func(string) []string { return []string{"db/migrations/202612200101_x.up.sql"} }, migration},
		"migration renamed away": {
			map[string]any{"files": []map[string]any{{"filename": "docs/old.sql", "previous_filename": "db/migrations/202612200101_x.up.sql"}}},
			nil, migration},
		"capped comparison":        {map[string]any{"files": fileList(many...)}, nil, unknown},
		"capped commit":            {nil, func(string) []string { return many }, unknown},
		"commit not readable":      {nil, func(string) []string { return nil }, unknown},
		"commits missing":          {map[string]any{"total_commits": 251}, nil, unknown},
		"more commits than read":   {map[string]any{"total_commits": 31, "commits": commits}, func(string) []string { return code }, unknown},
		"releases not in one line": {map[string]any{"status": "diverged"}, nil, unknown},
	} {
		t.Run(name, func(t *testing.T) {
			f, run := setup(t)
			f.compare, f.commit = tc.compare, tc.commit
			code, _, errs := run("probe", "-current-failed", "-dry-run")
			if code != 0 || !strings.Contains(errs, tc.want) {
				t.Errorf("code %d, report lacks %q:\n%s", code, tc.want, errs)
			}
			for _, bad := range []string{"candidate rollback", "no migrations ran"} {
				if strings.Contains(errs, bad) {
					t.Errorf("report contains %q:\n%s", bad, errs)
				}
			}
		})
	}
}

func TestUsage(t *testing.T) {
	_, run := setup(t)
	if code, _, _ := run(); code != 2 {
		t.Fatal("no args")
	}
	if code, _, _ := run("investigate"); code != 2 {
		t.Fatal("investigate without window")
	}
}
