// Package regress decides whether a failure is a regression and, if it is,
// gathers the evidence an agent needs to find and fix it (Operation Aum
// Regression). It holds no network code: cmd/regresscheck feeds it probe
// results, production deploys and the files and commits between two
// releases, and files the report it renders.
//
// A failure is a regression only when the same check passed earlier. A
// check that never passed is a missing feature, unfinished setup or a
// defect that was always there, and is reported as such, never as a
// regression.
package regress

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

// Probe is one result of a check, for example one run of the production
// uptime workflow.
type Probe struct {
	At time.Time
	OK bool
}

// Deploy is one successful production deploy: the commit that went live
// and when the deploy finished.
type Deploy struct {
	SHA string
	At  time.Time
}

// Verdict says what kind of failure a check is showing.
type Verdict string

const (
	// Healthy: the newest probe passed.
	Healthy Verdict = "healthy"
	// Regression: the check passed before and is failing now.
	Regression Verdict = "regression"
	// NoBaseline: the check has never passed in the history given, so this
	// is not a regression (missing feature, setup or pre-existing defect).
	NoBaseline Verdict = "no-baseline"
	// Unconfirmed: failing, but fewer times in a row than required, so it
	// may be a blip. No issue is filed.
	Unconfirmed Verdict = "unconfirmed"
)

// Classification is the result of Classify.
type Classification struct {
	Verdict  Verdict
	LastGood time.Time // newest passing probe before the failing streak
	FirstBad time.Time // first probe of the failing streak
	Failures int       // length of the failing streak
}

// Classify reads probes (any order) and decides the verdict. A failing
// streak shorter than minFailures is Unconfirmed.
func Classify(probes []Probe, minFailures int) Classification {
	if minFailures < 1 {
		minFailures = 1
	}
	ps := append([]Probe(nil), probes...)
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].At.Before(ps[j].At) })
	if len(ps) == 0 || ps[len(ps)-1].OK {
		return Classification{Verdict: Healthy}
	}
	c := Classification{}
	i := len(ps) - 1
	for ; i >= 0 && !ps[i].OK; i-- {
		c.Failures++
		c.FirstBad = ps[i].At
	}
	if i < 0 {
		c.Verdict = NoBaseline
		return c
	}
	c.LastGood = ps[i].At
	if c.Failures < minFailures {
		c.Verdict = Unconfirmed
		return c
	}
	c.Verdict = Regression
	return c
}

// LiveAt returns the deploy that was live at t: the newest deploy that
// finished at or before t. ok is false when none did.
func LiveAt(deploys []Deploy, t time.Time) (Deploy, bool) {
	var best Deploy
	found := false
	for _, d := range deploys {
		if d.At.After(t) {
			continue
		}
		if !found || d.At.After(best.At) {
			best, found = d, true
		}
	}
	return best, found
}

// Changes sorts the files changed between two releases into the kinds of
// change the order asks about.
type Changes struct {
	Migrations   []string
	Dependencies []string
	Config       []string
	FeatureFlags []string
	Code         []string
	Templates    []string
	Tests        []string
	Docs         []string
	// Incomplete says why the evidence may be missing files, such as a
	// comparison GitHub cut off. Empty means every file was seen. No
	// rollback is offered while it is set: a missing file may be a migration.
	Incomplete string
}

// AddMigrations records migration files found outside the net comparison,
// for example one a commit added and a later commit removed: it still ran
// if a release in between was deployed. Files already listed are skipped.
func (c *Changes) AddMigrations(files []string) {
	seen := make(map[string]bool, len(c.Migrations))
	for _, f := range c.Migrations {
		seen[f] = true
	}
	for _, f := range Categorize(files).Migrations {
		if !seen[f] {
			seen[f] = true
			c.Migrations = append(c.Migrations, f)
		}
	}
}

// Total is the number of files in all groups.
func (c Changes) Total() int {
	return len(c.Migrations) + len(c.Dependencies) + len(c.Config) + len(c.FeatureFlags) +
		len(c.Code) + len(c.Templates) + len(c.Tests) + len(c.Docs)
}

// featureFlagFiles are the code constants that switch whole features on or
// off. A change to one is listed as a feature flag change.
var featureFlagFiles = map[string]bool{
	"internal/domain/early_access.go": true,
}

// Categorize sorts changed file paths. Each file lands in exactly one group.
func Categorize(files []string) Changes {
	var c Changes
	for _, f := range files {
		base := path.Base(f)
		switch {
		case strings.HasPrefix(f, "db/migrations/"):
			c.Migrations = append(c.Migrations, f)
		case f == "go.mod" || f == "go.sum" || f == "Dockerfile":
			c.Dependencies = append(c.Dependencies, f)
		case featureFlagFiles[f] || strings.Contains(strings.ToLower(base), "flag"):
			c.FeatureFlags = append(c.FeatureFlags, f)
		case strings.HasPrefix(f, ".github/") || strings.HasPrefix(base, "fly") && strings.HasSuffix(base, ".toml") ||
			strings.HasPrefix(f, "internal/config/"):
			c.Config = append(c.Config, f)
		case strings.HasSuffix(f, "_test.go"):
			c.Tests = append(c.Tests, f)
		case strings.HasSuffix(f, ".md") || strings.HasPrefix(f, "docs/"):
			c.Docs = append(c.Docs, f)
		case strings.HasSuffix(f, ".html") || strings.HasSuffix(f, ".css") || strings.HasSuffix(f, ".js"):
			c.Templates = append(c.Templates, f)
		default:
			c.Code = append(c.Code, f)
		}
	}
	return c
}

// Commit is one commit between the last good release and the failing one.
type Commit struct {
	SHA     string
	Title   string // first line of the message
	Author  string
	PR      int // pull request number found in the title, 0 if none
	Touches int // files this commit changed that are not tests or docs (0 if unknown)
}

// Recommendation is the smallest safe next step. Rollback is never done by
// this package or command; it only says whether one is a candidate.
type Recommendation struct {
	Action            string
	RollbackCandidate bool
	Reason            string
}

// Recommend picks the next step from what changed.
func Recommend(good, bad Deploy, sameRelease bool, c Changes) Recommendation {
	switch {
	case sameRelease:
		return Recommendation{
			Action: "Do not roll back. No deploy happened between the last good probe and the failure, so code is not the suspect. " +
				"Check the database (/readyz), Fly machine health, certificates, DNS, secrets and outside services first (docs/incident-playbook.md).",
			Reason: "same release before and after",
		}
	case len(c.Migrations) > 0:
		return Recommendation{
			Action: fmt.Sprintf("Fix forward with the smallest revert or patch PR for the suspect commit, plus a regression test. "+
				"Rolling back to %s is NOT automatic: %d migration file(s) are in the window, and older code may not work with the new schema. "+
				"A person with merge authority decides using docs/migrations.md, \"Rolling back\".", short(good.SHA), len(c.Migrations)),
			Reason: "migrations in the window",
		}
	case c.Incomplete != "":
		return Recommendation{
			Action: fmt.Sprintf("Fix forward with the smallest revert or patch PR for the suspect commit, plus a regression test. "+
				"Rolling back to %s is not offered, because it is unknown whether migrations ran since then: %s. "+
				"Compare db/migrations/ between the two releases by hand before anyone considers a rollback (docs/migrations.md, \"Rolling back\").", short(good.SHA), c.Incomplete),
			Reason: "change evidence is incomplete",
		}
	default:
		return Recommendation{
			Action: fmt.Sprintf("Preferred: revert the suspect commit in a small PR with a regression test, through the normal review, CI and LOCK on #776. "+
				"If customers are blocked now, redeploying the last good image (git-%s) is a candidate rollback: no migrations ran since, "+
				"but it needs a session holding the LOCK and follows docs/deploy-smoke.md, \"Rolling back by hand\".", good.SHA),
			RollbackCandidate: true,
			Reason:            "no migrations in the window",
		}
	}
}

// Fingerprint identifies one regression episode: the same check failing
// since the same last good release. Reruns of the investigator find the
// open issue by this value and add to it instead of opening another.
func Fingerprint(check, lastGoodSHA string) string {
	sum := sha256.Sum256([]byte(check + "\x00" + lastGoodSHA))
	return hex.EncodeToString(sum[:])[:16]
}

// Marker is the hidden line that carries the fingerprint in an issue body.
func Marker(fp string) string { return "<!-- aum-regression:" + fp + " -->" }

// Report is everything an issue needs.
type Report struct {
	Check          string // what is checked, for example "Production uptime (/, /healthz, /readyz)"
	CheckID        string // stable id for the fingerprint, for example "uptime"
	Critical       bool   // customers cannot use AumKeeper at all
	Impact         string // affected customers and business impact
	Class          Classification
	Good, Bad      Deploy
	SameRelease    bool
	Commits        []Commit
	Changes        Changes
	Recommendation Recommendation
	EvidenceURL    string // the failing run
	Now            time.Time
}

// Title is the issue title.
func (r Report) Title() string {
	p := "P1"
	if r.Critical {
		p = "P0"
	}
	if r.Class.FirstBad.IsZero() {
		return fmt.Sprintf("%s Regression: %s", p, r.Check)
	}
	return fmt.Sprintf("%s Regression: %s failing since %s", p, r.Check, r.Class.FirstBad.UTC().Format("2006-01-02 15:04Z"))
}

// Markdown renders the issue body. It holds no customer names, contact
// details or order contents: only checks, commits and file paths.
func (r Report) Markdown() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("%s\n", Marker(Fingerprint(r.CheckID, r.Good.SHA)))
	w("**Opened automatically by the regression investigator (Operation Aum Regression).** It reads and reports; it changes nothing in production.\n\n")
	w("## What stopped working\n%s: failing %d time(s) in a row, first at %s.", r.Check, r.Class.Failures, when(r.Class.FirstBad))
	if r.EvidenceURL != "" {
		w(" Failing run: %s", r.EvidenceURL)
	}
	w("\n\n## When it last worked\n%s, with commit `%s` live.\n\n", when(r.Class.LastGood), short(r.Good.SHA))
	w("## Affected customers and business impact\n%s\n\n", r.Impact)
	w("## Suspected change and evidence\n")
	if r.SameRelease {
		w("No deploy between the last good probe and the failure (`%s` both times). The change is outside the code: infrastructure, data, secrets or an outside service.\n\n", short(r.Bad.SHA))
	} else {
		w("Release window: `%s` (good) → `%s` (failing), %d commit(s), %d file(s).\n\n", short(r.Good.SHA), short(r.Bad.SHA), len(r.Commits), r.Changes.Total())
		groups := []struct {
			name  string
			files []string
		}{
			{"Database migrations", r.Changes.Migrations},
			{"Dependencies", r.Changes.Dependencies},
			{"Configuration and workflows", r.Changes.Config},
			{"Feature flags", r.Changes.FeatureFlags},
			{"Application code", r.Changes.Code},
			{"Templates and assets", r.Changes.Templates},
		}
		for _, g := range groups {
			if len(g.files) == 0 {
				continue
			}
			w("- **%s** (%d): %s\n", g.name, len(g.files), list(g.files, 8))
		}
		if r.Changes.Incomplete != "" {
			w("- **This list may be incomplete:** %s.\n", r.Changes.Incomplete)
		}
		w("- Tests and docs: %d file(s), not suspects on their own.\n\n", len(r.Changes.Tests)+len(r.Changes.Docs))
		if s := Suspects(r.Commits, 5); len(s) > 0 {
			w("Most likely suspects (most non-test files changed first):\n")
			for _, c := range s {
				pr := ""
				if c.PR > 0 {
					pr = fmt.Sprintf(" #%d", c.PR)
				}
				w("- `%s`%s %s (%s)\n", short(c.SHA), pr, c.Title, c.Author)
			}
			w("\n")
		}
	}
	w("## Recommended fix or rollback\n%s\n\n", r.Recommendation.Action)
	w("## Accountable agent\nUnassigned. The first authorized agent claims this issue under AGENTS.md (claim comment before code) and owns it to verified recovery.\n\n")
	w("## Verification criteria\n")
	w("1. Reproduce the failure, then find the commit that causes it (bisect inside the window above if no suspect is obvious).\n")
	w("2. A regression test that fails before the fix and passes after it is merged with the fix.\n")
	w("3. Independent review at the exact head, green CI, merge and deploy under the LOCK on #776.\n")
	w("4. The same check passes on the deployed release (smoke check and the next probes), logged here.\n")
	w("5. If it was a rollback, the fix still needs steps 1–4 before the rolled-back change returns.\n\n")
	w("Rules: no destructive rollback, no security bypass and no customer-data change without the authorization AGENTS.md requires. Related: #1199, #1201, #776.\n")
	return b.String()
}

// Suspects returns up to n commits, the ones touching the most non-test,
// non-doc files first; ties keep newest first.
func Suspects(commits []Commit, n int) []Commit {
	cs := append([]Commit(nil), commits...)
	// Input is oldest first (GitHub compare order); newest first for ties.
	for i, j := 0, len(cs)-1; i < j; i, j = i+1, j-1 {
		cs[i], cs[j] = cs[j], cs[i]
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Touches > cs[j].Touches })
	if len(cs) > n {
		cs = cs[:n]
	}
	return cs
}

// PRNumber finds "(#123)" at the end of a squash-merge title.
func PRNumber(title string) int {
	i := strings.LastIndex(title, "(#")
	if i < 0 || !strings.HasSuffix(title, ")") {
		return 0
	}
	n := 0
	for _, ch := range title[i+2 : len(title)-1] {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

// when prints a time, or says it came from the investigator's own window.
func when(t time.Time) string {
	if t.IsZero() {
		return "time not recorded (window given by the investigating agent)"
	}
	return t.UTC().Format(time.RFC3339)
}

// short abbreviates a commit; an empty one (deploy history didn't reach
// it) reads "unknown" rather than an empty code span.
func short(sha string) string {
	if sha == "" {
		return "unknown"
	}
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func list(files []string, max int) string {
	q := make([]string, 0, max)
	for i, f := range files {
		if i == max {
			return strings.Join(q, ", ") + fmt.Sprintf(" and %d more", len(files)-max)
		}
		q = append(q, "`"+f+"`")
	}
	return strings.Join(q, ", ")
}
