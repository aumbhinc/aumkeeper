// Command regresscheck investigates a failing check and files one
// deduplicated GitHub issue when it is a regression (Operation Aum
// Regression; logic in internal/regress).
//
//	regresscheck probe -check-id uptime -check "Production uptime" \
//	    -workflow uptime.yml [-current-failed] [-run-url URL] [-min-failures 2] [-critical] [-dry-run]
//	    Reads the check's own workflow history and the production deploys
//	    (successful CI / Deploy runs on main), decides whether this is a
//	    regression and, if so, files or updates the issue. -current-failed
//	    counts the run that is calling it (still in progress) as a failure.
//	regresscheck investigate -good SHA -bad SHA [-check TEXT] [-dry-run]
//	    The same report for a window an agent already knows, for example a
//	    customer report whose last working release is known.
//
// It needs only GITHUB_TOKEN with contents:read, actions:read and
// issues:write on this repository. It never deploys, rolls back, merges or
// touches production data. Outputs verdict=… issue=… critical=… lines in
// the GITHUB_OUTPUT format on stdout.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"aumkeeper/internal/regress"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv, http.DefaultClient, time.Now))
}

type gh struct {
	api, repo, token string
	client           *http.Client
}

func (g gh) do(method, p string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, g.api+p, r)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return &apiError{status: resp.StatusCode, path: p, msg: strings.TrimSpace(string(data[:min(len(data), 300)]))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

type apiError struct {
	status int
	path   string
	msg    string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("GitHub %s: HTTP %d: %s", e.path, e.status, e.msg)
}

type ghRun struct {
	Conclusion string    `json:"conclusion"`
	Event      string    `json:"event"`
	HeadSHA    string    `json:"head_sha"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (g gh) runs(workflow string) ([]ghRun, error) {
	var out struct {
		Runs []ghRun `json:"workflow_runs"`
	}
	err := g.do("GET", fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?branch=main&status=completed&per_page=100", g.repo, url.PathEscape(workflow)), nil, &out)
	return out.Runs, err
}

func (g gh) probes(workflow string) ([]regress.Probe, error) {
	rs, err := g.runs(workflow)
	if err != nil {
		return nil, err
	}
	var ps []regress.Probe
	for _, r := range rs {
		switch r.Conclusion {
		case "success":
			ps = append(ps, regress.Probe{At: r.CreatedAt, OK: true})
		case "failure", "timed_out":
			ps = append(ps, regress.Probe{At: r.CreatedAt, OK: false})
		}
	}
	return ps, nil
}

func (g gh) deploys(workflow string) ([]regress.Deploy, error) {
	rs, err := g.runs(workflow)
	if err != nil {
		return nil, err
	}
	var ds []regress.Deploy
	for _, r := range rs {
		if r.Conclusion == "success" && r.Event == "push" {
			ds = append(ds, regress.Deploy{SHA: r.HeadSHA, At: r.UpdatedAt})
		}
	}
	return ds, nil
}

type ghCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commit"`
	Files []ghFile `json:"files"`
}

type ghFile struct {
	Filename string `json:"filename"`
	Previous string `json:"previous_filename"` // set when renamed
}

// names lists every path the files touch, old names of renames included.
func names(fs []ghFile) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Filename)
		if f.Previous != "" {
			out = append(out, f.Previous)
		}
	}
	return out
}

const (
	// maxCommitLookups caps the per-commit requests.
	maxCommitLookups = 30
	// maxFiles is where GitHub cuts off the file list of a comparison or a
	// commit. A list this long may be missing files.
	maxFiles = 300
)

// window reads what changed between two releases. Both the comparison and
// the single commits count as evidence of a migration. Anything that could
// hide one (a cut-off list, a commit not read, releases not in one line)
// sets Changes.Incomplete, which rules out rollback advice.
func (g gh) window(good, bad string) ([]regress.Commit, regress.Changes, error) {
	var cmp struct {
		Status  string     `json:"status"`
		Total   int        `json:"total_commits"`
		Commits []ghCommit `json:"commits"`
		Files   []ghFile   `json:"files"`
	}
	if err := g.do("GET", fmt.Sprintf("/repos/%s/compare/%s...%s", g.repo, good, bad), nil, &cmp); err != nil {
		return nil, regress.Changes{}, err
	}
	var gaps []string
	if cmp.Status != "ahead" {
		gaps = append(gaps, "the failing release does not directly follow the good one")
	}
	if len(cmp.Files) >= maxFiles {
		gaps = append(gaps, fmt.Sprintf("GitHub lists at most %d changed files", maxFiles))
	}
	if cmp.Total != len(cmp.Commits) {
		gaps = append(gaps, fmt.Sprintf("GitHub returned %d of %d commits", len(cmp.Commits), cmp.Total))
	}
	files := make([]string, 0, len(cmp.Files))
	for _, f := range cmp.Files {
		files = append(files, f.Filename)
	}
	changes := regress.Categorize(files)
	changes.AddMigrations(names(cmp.Files))

	commits := make([]regress.Commit, 0, len(cmp.Commits))
	unread := 0
	for i, c := range cmp.Commits {
		title, _, _ := strings.Cut(c.Commit.Message, "\n")
		rc := regress.Commit{SHA: c.SHA, Title: title, Author: c.Commit.Author.Name, PR: regress.PRNumber(title)}
		read := false
		if len(cmp.Commits)-i <= maxCommitLookups { // newest ones
			var full ghCommit
			if err := g.do("GET", fmt.Sprintf("/repos/%s/commits/%s", g.repo, c.SHA), nil, &full); err == nil {
				read = len(full.Files) < maxFiles
				changes.AddMigrations(names(full.Files))
				for _, f := range full.Files {
					ch := regress.Categorize([]string{f.Filename})
					if len(ch.Tests)+len(ch.Docs) == 0 {
						rc.Touches++
					}
				}
			}
		}
		if !read {
			unread++
		}
		commits = append(commits, rc)
	}
	if unread > 0 {
		gaps = append(gaps, fmt.Sprintf("the files of %d commit(s) could not be read in full", unread))
	}
	changes.Incomplete = strings.Join(gaps, "; ")
	return commits, changes, nil
}

type issue struct {
	Number int    `json:"number"`
	Body   string `json:"body"`
	PR     *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

// file opens the issue, or comments on the open one with the same
// fingerprint. It returns the issue number and whether it was new.
func (g gh) file(rep regress.Report, creator string) (int, bool, error) {
	marker := regress.Marker(regress.Fingerprint(rep.CheckID, rep.Good.SHA))
	var open []issue
	if err := g.do("GET", fmt.Sprintf("/repos/%s/issues?state=open&per_page=100&creator=%s", g.repo, url.QueryEscape(creator)), nil, &open); err != nil {
		return 0, false, err
	}
	for _, is := range open {
		if is.PR == nil && strings.Contains(is.Body, marker) {
			body := fmt.Sprintf("Still failing at %s (%d failure(s) in a row).", rep.Now.UTC().Format(time.RFC3339), rep.Class.Failures)
			if rep.EvidenceURL != "" {
				body += " Run: " + rep.EvidenceURL
			}
			return is.Number, false, g.do("POST", fmt.Sprintf("/repos/%s/issues/%d/comments", g.repo, is.Number), map[string]string{"body": body}, nil)
		}
	}
	var created issue
	req := map[string]any{"title": rep.Title(), "body": rep.Markdown(), "labels": []string{"regression"}}
	err := g.do("POST", fmt.Sprintf("/repos/%s/issues", g.repo), req, &created)
	var ae *apiError
	if errors.As(err, &ae) && ae.status == 422 { // label missing and the token may not create labels
		delete(req, "labels")
		err = g.do("POST", fmt.Sprintf("/repos/%s/issues", g.repo), req, &created)
	}
	return created.Number, true, err
}

func run(args []string, stdout, stderr io.Writer, getenv func(string) string, client *http.Client, now func() time.Time) int {
	if len(args) == 0 || (args[0] != "probe" && args[0] != "investigate") {
		fmt.Fprintln(stderr, "usage: regresscheck probe|investigate [flags]")
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	checkID := fs.String("check-id", "uptime", "stable id of the check (used for deduplication)")
	check := fs.String("check", "Production uptime (/, /healthz, /readyz)", "what is checked, in words")
	workflow := fs.String("workflow", "uptime.yml", "workflow file whose runs are the check's probes")
	deployWF := fs.String("deploy-workflow", "ci.yml", "workflow whose successful push runs on main are production deploys")
	currentFailed := fs.Bool("current-failed", false, "count the calling run as a failure now")
	runURL := fs.String("run-url", "", "link to the failing run")
	minFail := fs.Int("min-failures", 2, "failures in a row before it counts")
	critical := fs.Bool("critical", false, "customers cannot use AumKeeper at all when this fails")
	impact := fs.String("impact", "", "affected customers and business impact")
	good := fs.String("good", "", "investigate: last known good commit")
	bad := fs.String("bad", "", "investigate: failing commit")
	dry := fs.Bool("dry-run", false, "print the report instead of filing it")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	repo := getenv("GITHUB_REPOSITORY")
	if repo == "" {
		repo = "aumbhinc/aumkeeper"
	}
	api := getenv("GITHUB_API_URL")
	if api == "" {
		api = "https://api.github.com"
	}
	g := gh{api: strings.TrimRight(api, "/"), repo: repo, token: getenv("GITHUB_TOKEN"), client: client}
	t := now()
	if *impact == "" {
		*impact = "Unknown until investigated. Name the businesses and workflows affected here, without customer contact details."
		if *critical {
			*impact = "Every visitor and every business: AumKeeper's public site or database is not answering, so no one can sign in, sell or take online orders."
		}
	}
	rep := regress.Report{Check: *check, CheckID: *checkID, Critical: *critical, Impact: *impact, EvidenceURL: *runURL, Now: t}
	// windowKnown is false when the deploy history doesn't reach back to
	// the last good probe: then no release is named as before or after,
	// and nothing is offered for rollback.
	windowKnown := true

	if args[0] == "investigate" {
		if *good == "" || *bad == "" {
			fmt.Fprintln(stderr, "investigate needs -good and -bad")
			return 2
		}
		rep.Class = regress.Classification{Verdict: regress.Regression, Failures: 1}
		rep.Good, rep.Bad = regress.Deploy{SHA: *good}, regress.Deploy{SHA: *bad}
	} else {
		probes, err := g.probes(*workflow)
		if err != nil {
			fmt.Fprintln(stderr, "regresscheck:", err)
			return 1
		}
		if *currentFailed {
			probes = append(probes, regress.Probe{At: t, OK: false})
		}
		rep.Class = regress.Classify(probes, *minFail)
		fmt.Fprintf(stdout, "verdict=%s\n", rep.Class.Verdict)
		if rep.Class.Verdict != regress.Regression {
			fmt.Fprintf(stderr, "regresscheck: %s, no issue filed (%d failure(s) in a row)\n", rep.Class.Verdict, rep.Class.Failures)
			return 0
		}
		deploys, err := g.deploys(*deployWF)
		if err != nil {
			fmt.Fprintln(stderr, "regresscheck:", err)
			return 1
		}
		var ok1, ok2 bool
		rep.Good, ok1 = regress.LiveAt(deploys, rep.Class.LastGood)
		rep.Bad, ok2 = regress.LiveAt(deploys, rep.Class.FirstBad)
		windowKnown = ok1 && ok2
		if !windowKnown {
			fmt.Fprintln(stderr, "regresscheck: production deploy history does not cover the window; filing without a release diff")
		}
		rep.SameRelease = windowKnown && rep.Good.SHA == rep.Bad.SHA
	}
	if windowKnown && !rep.SameRelease && rep.Good.SHA != "" && rep.Bad.SHA != "" {
		commits, changes, err := g.window(rep.Good.SHA, rep.Bad.SHA)
		if err != nil {
			fmt.Fprintln(stderr, "regresscheck:", err)
			return 1
		}
		rep.Commits, rep.Changes = commits, changes
	}
	rep.Recommendation = regress.Recommend(rep.Good, rep.Bad, rep.SameRelease, rep.Changes)
	if !windowKnown {
		rep.Recommendation = regress.Recommendation{
			Action: "Release window unknown: the production deploy history read here does not reach back to the last good probe, so no release is named and nothing is offered for rollback. " +
				"Find the last good release by hand (deploy records, #776), then run `regresscheck investigate -good SHA -bad SHA` for the window.",
			Reason: "deploy history does not cover the window",
		}
	}
	fmt.Fprintf(stdout, "critical=%t\n", rep.Critical)
	if *dry {
		fmt.Fprintf(stderr, "%s\n\n%s", rep.Title(), rep.Markdown())
		return 0
	}
	creator := getenv("REGRESSION_ISSUE_CREATOR")
	if creator == "" {
		creator = "github-actions[bot]"
	}
	n, created, err := g.file(rep, creator)
	if err != nil {
		fmt.Fprintln(stderr, "regresscheck:", err)
		return 1
	}
	fmt.Fprintf(stdout, "issue=%d\nnew=%t\n", n, created)
	return 0
}
