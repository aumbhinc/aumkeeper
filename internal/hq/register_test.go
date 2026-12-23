package hq

import (
	"fmt"
	"strings"
	"testing"
)

// The register built into the app must load, name every Headquarters
// milestone of the order (#1144), state a status on every row, and hold
// nothing that belongs to a business or to a private account.
func TestEmbeddedRegister(t *testing.T) {
	r, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]Node{}
	rows := 0
	var walk func(n Node)
	walk = func(n Node) {
		rows++
		if n.Key != "" {
			keys[n.Key] = n
		}
		if !knownStatus(n.Status) {
			t.Errorf("%s: status %q", n.Title, n.Status)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(r.Root)
	if rows < 20 {
		t.Fatalf("only %d rows: the register did not load whole", rows)
	}
	for i := 1; i <= 12; i++ {
		key := fmt.Sprintf("HQ-%02d", i)
		m, ok := keys[key]
		if !ok {
			t.Errorf("milestone %s is missing", key)
			continue
		}
		if m.Level != "milestone" {
			t.Errorf("%s: level %q, want milestone", key, m.Level)
		}
	}
	if hq, ok := keys["HQ"]; !ok || hq.Issue != 1144 || len(hq.Children) != 12 {
		t.Errorf("the Headquarters program should point at issue 1144 and hold twelve milestones, got %+v", hq.Issue)
	}

	// The repository is public and the page is the platform plane: no
	// email address, no money figure and no account usage figure.
	text := string(registerJSON)
	for _, banned := range []string{"@", "$", "%"} {
		if strings.Contains(text, banned) {
			t.Errorf("the register contains %q: no addresses, amounts or usage figures belong in it", banned)
		}
	}
	// Every link stays inside the AumKeeper repository.
	for _, part := range strings.Split(text, `"url": "`)[1:] {
		if !strings.HasPrefix(part, Repo) {
			t.Errorf("a link leaves the repository: %.60s", part)
		}
	}
}

// A register that guesses is refused whole: a missing status is not read
// as done, a blocked row says what blocks it, and a row that claims a
// result links to where it can be checked.
func TestParseRefuses(t *testing.T) {
	const head = `{"asOf":"2026-12-18T22:30:00Z","source":"test","root":`
	ok := head + `{"level":"portfolio","title":"All","status":"unknown","children":[
		{"level":"program","key":"A","title":"One","status":"deployed","evidence":[{"label":"run","url":"` + Repo + `issues/1"}]},
		{"level":"program","key":"B","title":"Two","status":"blocked","blocker":"waits","dependsOn":["A"],
		 "children":[{"level":"issue","title":"Three","status":"not_started","issue":3}]}]}}`
	r, err := Parse([]byte(ok))
	if err != nil {
		t.Fatalf("a correct register was refused: %v", err)
	}
	if got := r.Root.Tally(); got[StatusDeployed] != 1 || got[StatusBlocked] != 1 || got[StatusUnknown] != 0 {
		t.Errorf("tally = %v", got)
	}
	if got := r.Root.Children[1].Children[0].IssueURL(); got != Repo+"issues/3" {
		t.Errorf("issue link = %q", got)
	}
	if got := r.Root.PullURL(); got != "" {
		t.Errorf("a row with no pull request links to %q", got)
	}

	refused := map[string]string{
		"no status":                 head + `{"level":"portfolio","title":"All"}}`,
		"empty status":              head + `{"level":"portfolio","title":"All","status":""}}`,
		"invented status":           head + `{"level":"portfolio","title":"All","status":"done"}}`,
		"no title":                  head + `{"level":"portfolio","title":" ","status":"unknown"}}`,
		"unknown level":             head + `{"level":"galaxy","title":"All","status":"unknown"}}`,
		"child above its parent":    head + `{"level":"program","title":"All","status":"unknown","children":[{"level":"portfolio","title":"Up","status":"unknown"}]}}`,
		"child level with parent":   head + `{"level":"program","title":"All","status":"unknown","children":[{"level":"program","title":"Same","status":"unknown"}]}}`,
		"blocked without a blocker": head + `{"level":"portfolio","title":"All","status":"blocked"}}`,
		"deployed without evidence": head + `{"level":"portfolio","title":"All","status":"deployed"}}`,
		"accepted without evidence": head + `{"level":"portfolio","title":"All","status":"accepted"}}`,
		"evidence off the repo":     head + `{"level":"portfolio","title":"All","status":"verified","evidence":[{"label":"x","url":"https://example.com/"}]}}`,
		"script link":               head + `{"level":"portfolio","title":"All","status":"unknown","evidence":[{"label":"x","url":"javascript:alert(1)"}]}}`,
		"duplicate key":             head + `{"level":"portfolio","key":"K","title":"All","status":"unknown","children":[{"level":"program","key":"K","title":"Again","status":"unknown"}]}}`,
		"dangling dependency":       head + `{"level":"portfolio","title":"All","status":"unknown","dependsOn":["NOWHERE"]}}`,
		"depends on itself":         head + `{"level":"portfolio","key":"K","title":"All","status":"unknown","dependsOn":["K"]}}`,
		"unknown field":             head + `{"level":"portfolio","title":"All","status":"unknown","tenant":7}}`,
		"no date":                   `{"source":"test","root":{"level":"portfolio","title":"All","status":"unknown"}}`,
		"no source":                 `{"asOf":"2026-12-18T22:30:00Z","root":{"level":"portfolio","title":"All","status":"unknown"}}`,
		"not JSON":                  `register`,
		"second object after it":    ok + ` {"asOf":"2026-12-18T22:30:00Z"}`,
		"stray closing bracket":     ok + `]`,
	}
	for name, doc := range refused {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
}

func TestLabels(t *testing.T) {
	for _, s := range Statuses {
		if s.Label() == "" || (s != StatusUnknown && s.Label() == "Unknown") {
			t.Errorf("status %q has no label of its own", s)
		}
	}
	if got := Status("").Label(); got != "Unknown" {
		t.Errorf("an empty status reads %q, want Unknown", got)
	}
	if got := Level("milestone").Label(); got != "Milestone" {
		t.Errorf("level label = %q", got)
	}
	if got := Level("").Label(); got != "" {
		t.Errorf("empty level label = %q", got)
	}
}
