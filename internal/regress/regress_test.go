package regress

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func TestClassify(t *testing.T) {
	tests := []struct {
		name     string
		probes   []Probe
		min      int
		want     Verdict
		failures int
	}{
		{"no history", nil, 2, Healthy, 0},
		{"passing", []Probe{{at(0), false}, {at(10), true}}, 2, Healthy, 0},
		{"never passed is not a regression", []Probe{{at(0), false}, {at(10), false}}, 1, NoBaseline, 2},
		{"one blip is unconfirmed", []Probe{{at(0), true}, {at(10), false}}, 2, Unconfirmed, 1},
		{"regression", []Probe{{at(0), true}, {at(10), false}, {at(20), false}}, 2, Regression, 2},
		{"unsorted input", []Probe{{at(20), false}, {at(0), true}, {at(10), false}}, 2, Regression, 2},
		{"min below one acts as one", []Probe{{at(0), true}, {at(10), false}}, 0, Regression, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := Classify(tc.probes, tc.min)
			if c.Verdict != tc.want || c.Failures != tc.failures {
				t.Fatalf("got %s/%d, want %s/%d", c.Verdict, c.Failures, tc.want, tc.failures)
			}
		})
	}
	c := Classify([]Probe{{at(0), true}, {at(5), true}, {at(10), false}, {at(20), false}}, 2)
	if !c.LastGood.Equal(at(5)) || !c.FirstBad.Equal(at(10)) {
		t.Fatalf("window = %v..%v", c.LastGood, c.FirstBad)
	}
}

func TestLiveAt(t *testing.T) {
	ds := []Deploy{{"b", at(10)}, {"a", at(0)}, {"c", at(30)}}
	if d, ok := LiveAt(ds, at(15)); !ok || d.SHA != "b" {
		t.Fatalf("at 15: %v %v", d, ok)
	}
	if d, ok := LiveAt(ds, at(10)); !ok || d.SHA != "b" {
		t.Fatalf("finish time counts as live: %v", d)
	}
	if _, ok := LiveAt(ds, at(-1)); ok {
		t.Fatal("nothing was live before the first deploy")
	}
}

func TestCategorize(t *testing.T) {
	c := Categorize([]string{
		"db/migrations/202612201900_x.up.sql", "go.mod", "Dockerfile",
		"internal/domain/early_access.go", "internal/aum/flags.go",
		"fly.toml", ".github/workflows/ci.yml", "internal/config/config.go",
		"api/handlers/x.go", "api/handlers/x_test.go", "docs/a.md", "AGENTS.md",
		"api/handlers/commerce_pages/merchant_store.html",
	})
	check := func(name string, got []string, want int) {
		t.Helper()
		if len(got) != want {
			t.Errorf("%s = %v, want %d", name, got, want)
		}
	}
	check("migrations", c.Migrations, 1)
	check("deps", c.Dependencies, 2)
	check("flags", c.FeatureFlags, 2)
	check("config", c.Config, 3)
	check("code", c.Code, 1)
	check("tests", c.Tests, 1)
	check("docs", c.Docs, 2)
	check("templates", c.Templates, 1)
	if c.Total() != 13 {
		t.Errorf("total %d", c.Total())
	}
}

func TestRecommend(t *testing.T) {
	good, bad := Deploy{SHA: "aaaaaaaaaaaa"}, Deploy{SHA: "bbbbbbbbbbbb"}
	if r := Recommend(good, bad, true, Changes{}); r.RollbackCandidate || !strings.Contains(r.Action, "Do not roll back") {
		t.Errorf("same release: %+v", r)
	}
	if r := Recommend(good, bad, false, Changes{Migrations: []string{"m.up.sql"}}); r.RollbackCandidate || !strings.Contains(r.Action, "NOT automatic") {
		t.Errorf("migrations: %+v", r)
	}
	if r := Recommend(good, bad, false, Changes{Code: []string{"x.go"}}); !r.RollbackCandidate || !strings.Contains(r.Action, "git-aaaaaaaaaaaa") {
		t.Errorf("code only: %+v", r)
	}
}

func TestFingerprintStableAndDistinct(t *testing.T) {
	first, again := Fingerprint("uptime", "a"), Fingerprint("uptime", "a")
	if first != again || len(first) != 16 {
		t.Fatalf("not stable: %q %q", first, again)
	}
	if Fingerprint("uptime", "a") == Fingerprint("uptime", "b") || Fingerprint("uptime", "a") == Fingerprint("smoke", "a") {
		t.Fatal("not distinct")
	}
}

func TestPRNumber(t *testing.T) {
	for title, want := range map[string]int{
		"Store web address: accept a pasted full link (#1188, Kramers Glass) (#1190)": 1190,
		"Fix thing (#12)": 12,
		"No PR":           0,
		"Odd (#12a)":      0,
	} {
		if got := PRNumber(title); got != want {
			t.Errorf("%q = %d, want %d", title, got, want)
		}
	}
}

func TestSuspectsOrder(t *testing.T) {
	cs := []Commit{{SHA: "old", Touches: 1}, {SHA: "big", Touches: 5}, {SHA: "new", Touches: 1}}
	s := Suspects(cs, 2)
	if len(s) != 2 || s[0].SHA != "big" || s[1].SHA != "new" {
		t.Fatalf("%+v", s)
	}
}

func TestMarkdownHasEveryRequiredSectionAndNoGuessing(t *testing.T) {
	r := Report{
		Check: "Production uptime", CheckID: "uptime", Critical: true, Impact: "Every visitor.",
		Class: Classification{Verdict: Regression, LastGood: at(0), FirstBad: at(10), Failures: 2},
		Good:  Deploy{SHA: "aaaaaaaaaaaa"}, Bad: Deploy{SHA: "bbbbbbbbbbbb"},
		Commits: []Commit{{SHA: "cccccccccccc", Title: "Change (#9)", Author: "x", PR: 9, Touches: 2}},
		Changes: Changes{Code: []string{"a.go"}},
	}
	r.Recommendation = Recommend(r.Good, r.Bad, false, r.Changes)
	md := r.Markdown()
	for _, want := range []string{
		Marker(Fingerprint("uptime", "aaaaaaaaaaaa")),
		"## What stopped working", "## When it last worked", "## Affected customers and business impact",
		"## Suspected change and evidence", "## Recommended fix or rollback", "## Accountable agent",
		"## Verification criteria", "`cccccccc` #9", "regression test",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !strings.HasPrefix(r.Title(), "P0 Regression") {
		t.Errorf("title %q", r.Title())
	}
	r.SameRelease = true
	if md := r.Markdown(); !strings.Contains(md, "outside the code") || strings.Contains(md, "Most likely suspects") {
		t.Errorf("same-release report should not name code suspects:\n%s", md)
	}
}
