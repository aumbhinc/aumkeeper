// Package hq holds the Headquarters portfolio register (#1144): AumKeeper's
// own programs, milestones and issues, as staff read them on /admin/hq.
//
// The register is register.json, a file in the repository that is built
// into the app. It describes AumKeeper's own work only. It holds no
// business's data, and nothing here reads the database.
//
// It is a bridge. The order asks for one tenant-scoped engine (portfolio,
// program, project, epic, milestone, issue, task) that AumKeeper itself
// uses as any business does. Until that engine exists (HQ-04, HQ-10), this
// file uses the same level names so its rows can be moved into it. Do not
// build a second engine on top of this package.
package hq

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed register.json
var registerJSON []byte

// Repo is where every issue, pull request and evidence link points.
const Repo = "https://github.com/aumbhinc/aumkeeper/"

// Status is how far a piece of work has come. Unknown is a status of its
// own: it must be written out, and it never means done.
type Status string

const (
	StatusUnknown    Status = "unknown"
	StatusNotStarted Status = "not_started"
	StatusInProgress Status = "in_progress"
	StatusBlocked    Status = "blocked"
	StatusMerged     Status = "merged"
	StatusDeployed   Status = "deployed"
	StatusVerified   Status = "verified"
	StatusAccepted   Status = "accepted"
)

// Statuses lists every status in the order pages show them.
var Statuses = []Status{StatusBlocked, StatusInProgress, StatusNotStarted, StatusUnknown,
	StatusMerged, StatusDeployed, StatusVerified, StatusAccepted}

// Label is the status in plain words.
func (s Status) Label() string {
	switch s {
	case StatusUnknown:
		return "Unknown"
	case StatusNotStarted:
		return "Not started"
	case StatusInProgress:
		return "In progress"
	case StatusBlocked:
		return "Blocked"
	case StatusMerged:
		return "Merged"
	case StatusDeployed:
		return "Deployed"
	case StatusVerified:
		return "Verified on production"
	case StatusAccepted:
		return "Accepted by an owner"
	}
	return "Unknown"
}

// needsEvidence reports whether the status claims something happened, so
// that the row must link to where it can be checked.
func (s Status) needsEvidence() bool {
	return s == StatusMerged || s == StatusDeployed || s == StatusVerified || s == StatusAccepted
}

// Level is a row's place in the hierarchy. Every level is optional; a
// child is always below its parent.
type Level string

// Levels lists the hierarchy from the top down.
var Levels = []Level{"enterprise", "portfolio", "program", "project", "epic", "milestone", "issue", "task", "subtask"}

func (l Level) rank() int {
	for i, known := range Levels {
		if l == known {
			return i
		}
	}
	return -1
}

// Label is the level with a capital letter.
func (l Level) Label() string {
	if l == "" {
		return ""
	}
	return strings.ToUpper(string(l[:1])) + string(l[1:])
}

// Link is a piece of evidence: where a claim can be checked.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Node is one row of the register.
type Node struct {
	Level Level `json:"level"`
	// Key names the row for DependsOn ("HQ-01"). Optional; unique.
	Key    string `json:"key,omitempty"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	Owner  string `json:"owner,omitempty"`
	// Issue and Pull are numbers in the AumKeeper repository.
	Issue int `json:"issue,omitempty"`
	Pull  int `json:"pull,omitempty"`
	// DependsOn lists the keys of rows this one waits for.
	DependsOn []string `json:"dependsOn,omitempty"`
	// Blocker says what stops the work. Required when Status is blocked.
	Blocker string `json:"blocker,omitempty"`
	Budget  string `json:"budget,omitempty"`
	Note    string `json:"note,omitempty"`
	// Evidence is required for merged, deployed, verified and accepted.
	Evidence []Link `json:"evidence,omitempty"`
	Children []Node `json:"children,omitempty"`
}

// IssueURL is the row's issue on GitHub, or "" when it has none.
func (n Node) IssueURL() string {
	if n.Issue <= 0 {
		return ""
	}
	return Repo + "issues/" + strconv.Itoa(n.Issue)
}

// PullURL is the row's pull request on GitHub, or "" when it has none.
func (n Node) PullURL() string {
	if n.Pull <= 0 {
		return ""
	}
	return Repo + "pull/" + strconv.Itoa(n.Pull)
}

// Tally counts the row's direct children by status.
func (n Node) Tally() map[Status]int {
	t := make(map[Status]int, len(Statuses))
	for _, c := range n.Children {
		t[c.Status]++
	}
	return t
}

// Register is the whole file.
type Register struct {
	// AsOf is when the rows were last checked against their sources. The
	// register does not update itself.
	AsOf   time.Time `json:"asOf"`
	Source string    `json:"source"`
	Root   Node      `json:"root"`
}

const (
	maxNodes = 500
	maxText  = 600
)

// Parse reads a register and checks it. A register that fails a check is
// not shown at all, so a page never presents a guess as a fact.
func Parse(data []byte) (Register, error) {
	var r Register
	// One JSON value and nothing after it: the decoder alone would stop
	// after the first object and ignore a second one or a stray bracket.
	if !json.Valid(data) {
		return Register{}, fmt.Errorf("hq register: not a single valid JSON document")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Register{}, fmt.Errorf("hq register: %w", err)
	}
	if err := r.validate(); err != nil {
		return Register{}, fmt.Errorf("hq register: %w", err)
	}
	return r, nil
}

func (r Register) validate() error {
	if r.AsOf.IsZero() {
		return fmt.Errorf("asOf is missing")
	}
	if strings.TrimSpace(r.Source) == "" {
		return fmt.Errorf("source is missing")
	}
	keys := map[string]bool{}
	count := 0
	var walk func(n Node, parent int, path string) error
	walk = func(n Node, parent int, path string) error {
		count++
		if count > maxNodes {
			return fmt.Errorf("more than %d rows", maxNodes)
		}
		where := path + "/" + n.Title
		if strings.TrimSpace(n.Title) == "" {
			return fmt.Errorf("%s: a row has no title", path)
		}
		rank := n.Level.rank()
		if rank < 0 {
			return fmt.Errorf("%s: level %q is not known", where, n.Level)
		}
		if rank <= parent {
			return fmt.Errorf("%s: level %q is not below its parent", where, n.Level)
		}
		if !knownStatus(n.Status) {
			return fmt.Errorf("%s: status %q is not known (write \"unknown\" when nothing is evidenced)", where, n.Status)
		}
		if n.Status == StatusBlocked && strings.TrimSpace(n.Blocker) == "" {
			return fmt.Errorf("%s: blocked, but no blocker is given", where)
		}
		if n.Status.needsEvidence() && len(n.Evidence) == 0 {
			return fmt.Errorf("%s: status %q needs an evidence link", where, n.Status)
		}
		if n.Issue < 0 || n.Pull < 0 {
			return fmt.Errorf("%s: issue and pull numbers cannot be negative", where)
		}
		for _, text := range []string{n.Title, n.Owner, n.Blocker, n.Budget, n.Note} {
			if len(text) > maxText {
				return fmt.Errorf("%s: a text is longer than %d bytes", where, maxText)
			}
		}
		for _, e := range n.Evidence {
			if strings.TrimSpace(e.Label) == "" || !strings.HasPrefix(e.URL, Repo) {
				return fmt.Errorf("%s: evidence must have a label and a link under %s", where, Repo)
			}
		}
		if n.Key != "" {
			if keys[n.Key] {
				return fmt.Errorf("%s: key %q is used twice", where, n.Key)
			}
			keys[n.Key] = true
		}
		for _, c := range n.Children {
			if err := walk(c, rank, where); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(r.Root, -1, ""); err != nil {
		return err
	}
	var deps func(n Node) error
	deps = func(n Node) error {
		for _, d := range n.DependsOn {
			if !keys[d] {
				return fmt.Errorf("%s: depends on %q, which is not a key in the register", n.Title, d)
			}
			if d == n.Key {
				return fmt.Errorf("%s: depends on itself", n.Title)
			}
		}
		for _, c := range n.Children {
			if err := deps(c); err != nil {
				return err
			}
		}
		return nil
	}
	return deps(r.Root)
}

func knownStatus(s Status) bool {
	for _, known := range Statuses {
		if s == known {
			return true
		}
	}
	return false
}

// Load returns the register built into the app. It is parsed once.
var Load = sync.OnceValues(func() (Register, error) { return Parse(registerJSON) })
