package routines

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Features are the things a site may have. A routine that needs one the
// site lacks is left out.
var Features = map[string]string{
	"fuel":        "Fuel pumps",
	"tanks":       "Underground fuel tanks",
	"kitchen":     "A kitchen that cooks",
	"fryer":       "Deep fryers",
	"hood":        "A kitchen hood with a fire system",
	"grease_trap": "A grease trap",
	"ice_machine": "An ice machine",
	"cold_food":   "Coolers or freezers with food",
	"lottery":     "Lottery tickets",
	"alcohol":     "Alcohol sales",
	"tobacco":     "Tobacco or vape sales",
	"online":      "Online ordering",
}

// Site is what is known about one location.
type Site struct {
	// Jurisdictions apply in order, widest first: "us-la", then a parish,
	// county or city.
	Jurisdictions []string
	Has           []string // Features keys
}

// Jurisdiction is what a state or a local government adds to or changes in
// the shared library.
type Jurisdiction struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Within  string `json:"within,omitempty"` // the wider jurisdiction it needs
	Checked string `json:"checked"`          // the day its sources were read
	// Unknown lists what was not verified, for the owner to ask about.
	Unknown []string     `json:"unknown"`
	Change  []RuleChange `json:"change,omitempty"`
	Add     []Template   `json:"add,omitempty"`
}

// RuleChange tightens or explains one library routine.
type RuleChange struct {
	Key        string   `json:"key"`
	Basis      string   `json:"basis,omitempty"`
	Cadence    string   `json:"cadence,omitempty"`
	DueMinutes int      `json:"due_minutes,omitempty"`
	Source     string   `json:"source,omitempty"`
	Confirm    string   `json:"confirm,omitempty"`
	AddSteps   []string `json:"add_steps,omitempty"`
	// AddAfter is how many steps come before AddSteps; 0 puts them last.
	AddAfter int `json:"add_after,omitempty"`
}

//go:embed jurisdictions/*.json
var jurisdictionFiles embed.FS

var jurisdictions = sync.OnceValues(func() (map[string]Jurisdiction, error) {
	entries, err := jurisdictionFiles.ReadDir("jurisdictions")
	if err != nil {
		return nil, err
	}
	out := map[string]Jurisdiction{}
	for _, e := range entries {
		data, err := jurisdictionFiles.ReadFile("jurisdictions/" + e.Name())
		if err != nil {
			return nil, err
		}
		var j Jurisdiction
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&j); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if j.Key != strings.TrimSuffix(e.Name(), ".json") {
			return nil, fmt.Errorf("%s: key is %q", e.Name(), j.Key)
		}
		if _, err := time.Parse(time.DateOnly, j.Checked); err != nil {
			return nil, fmt.Errorf("%s: checked: %w", e.Name(), err)
		}
		for _, t := range j.Add {
			if err := t.Validate(); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", e.Name(), t.Key, err)
			}
		}
		out[j.Key] = j
	}
	return out, nil
})

// Plan is a package fitted to a site.
type Plan struct {
	Routines []Template
	// Skipped names routines left out because the site lacks what they need.
	Skipped []string
	// Ask is what the owner still has to check with an authority.
	Ask []string
}

// Places lists the jurisdictions in the library, widest first.
func Places() ([]Jurisdiction, error) {
	all, err := jurisdictions()
	if err != nil {
		return nil, err
	}
	var out []Jurisdiction
	for _, j := range all {
		out = append(out, j)
	}
	slices.SortFunc(out, func(a, b Jurisdiction) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// ForSite fits a package to a site: it drops what the site has no use for,
// then applies each jurisdiction. With no jurisdiction it says so, because
// federal rules alone are never the whole answer.
func ForSite(packageKey string, site Site) (Plan, error) {
	var p Plan
	_, list, err := Load(packageKey)
	if err != nil {
		return p, err
	}
	all, err := jurisdictions()
	if err != nil {
		return p, err
	}
	fits := func(t Template) bool {
		for _, n := range t.Needs {
			if !slices.ContainsFunc(strings.Split(n, "|"), func(f string) bool { return slices.Contains(site.Has, f) }) {
				p.Skipped = append(p.Skipped, t.Title)
				return false
			}
		}
		return true
	}
	for _, t := range list {
		if fits(t) {
			p.Routines = append(p.Routines, t)
		}
	}
	if len(site.Jurisdictions) == 0 {
		p.Ask = append(p.Ask, "Which state and local rules apply. Only federal rules are included.")
	}
	for i, key := range site.Jurisdictions {
		j, ok := all[key]
		if !ok {
			p.Ask = append(p.Ask, fmt.Sprintf("The rules for %q are not in the library yet.", key))
			continue
		}
		if j.Within != "" && !slices.Contains(site.Jurisdictions[:i], j.Within) {
			return p, fmt.Errorf("%s applies only within %s", key, j.Within)
		}
		p.Ask = append(p.Ask, j.Unknown...)
		for _, c := range j.Change {
			i := slices.IndexFunc(p.Routines, func(t Template) bool { return t.Key == c.Key })
			if i < 0 {
				continue // the site does not have it
			}
			t, err := c.apply(p.Routines[i])
			if err != nil {
				return p, fmt.Errorf("%s: %s: %w", key, c.Key, err)
			}
			p.Routines[i] = t
		}
		for _, t := range j.Add {
			if fits(t) {
				p.Routines = append(p.Routines, t)
			}
		}
	}
	return p, nil
}

// apply refuses to make a routine rarer or slower: a local rule may ask for
// more than the library, never excuse less.
func (c RuleChange) apply(t Template) (Template, error) {
	was := t
	if c.Cadence != "" {
		t.Cadence = c.Cadence
	}
	if c.DueMinutes != 0 {
		t.DueMinutes = c.DueMinutes
	}
	if c.Basis != "" {
		t.Basis = c.Basis
	}
	if c.Source != "" {
		t.Source = c.Source
	}
	if c.Confirm != "" {
		t.Confirm = c.Confirm
	}
	at := len(t.Steps)
	if c.AddAfter > 0 {
		at = min(c.AddAfter, at)
	}
	t.Steps = slices.Insert(slices.Clone(t.Steps), at, c.AddSteps...)
	if err := t.Validate(); err != nil {
		return t, err
	}
	if why := Loosens(was, t); why != "" {
		return t, fmt.Errorf("it %s", why)
	}
	return t, nil
}

// strength orders the reasons a routine exists.
var strength = map[string]int{BasisAdvice: 0, "": 0, BasisStandard: 1, BasisSafety: 1, BasisLaw: 2}

// Loosens says how now asks for less than was, or "" when it does not. It
// guards what a rule or people's safety asks for against quiet edits.
func Loosens(was, now Template) string {
	a, errA := ParseCadence(was.Cadence)
	b, errB := ParseCadence(now.Cadence)
	if errA != nil || errB != nil {
		return "has a timing that can't be read"
	}
	if (a.Unit == OnEvent || b.Unit == OnEvent) && was.Cadence != now.Cadence {
		return "starts from something else"
	}
	more := true
	// Two sample days: a kitchen that never closes, and one that does.
	for _, k := range []Window{{0, 0}, {10 * 60, 22 * 60}} {
		set := Settings{ShiftStarts: []int{0, 8 * 60, 16 * 60}, Kitchen: &k}
		if b.PerDay(set) < a.PerDay(set)-1e-9 {
			return "comes less often"
		}
		more = more && b.PerDay(set) > a.PerDay(set)+1e-9
	}
	// Alcohol locked at noon, or doors checked by day, is no check at all.
	sameHours := (a.Window == nil) == (b.Window == nil) && (a.Window == nil || *a.Window == *b.Window) && a.Kitchen == b.Kitchen
	if a.String() != b.String() && (!more || a.Unit != Minutes || !sameHours) {
		return "comes at another time"
	}
	switch {
	case !strings.EqualFold(now.Role, was.Role) && !strings.EqualFold(now.Role, AnyoneOnShift):
		return "goes to another job"
	case now.Due() > was.Due():
		return "allows more time"
	case slices.Index(Priorities, now.Priority) < slices.Index(Priorities, was.Priority):
		return "has a lower priority"
	case strength[now.Basis] < strength[was.Basis]:
		return "has a weaker reason"
	case was.Approval && !now.Approval:
		return "is no longer checked by a manager"
	}
	// Every step stays, in order, and the first stays first: "Leave now"
	// must not follow anything.
	next := 0
	for i, s := range was.Steps {
		at := slices.Index(now.Steps[next:], s)
		if at < 0 || i == 0 && at > 0 {
			return fmt.Sprintf("drops, moves or rewords the step %q", s)
		}
		next += at + 1
	}
	for _, p := range was.Proof {
		if !slices.ContainsFunc(now.Proof, func(q Proof) bool {
			return q.Kind == p.Kind && q.Label == p.Label && tighter(p.Min, q.Min, 1) && tighter(p.Max, q.Max, -1)
		}) {
			return "drops or loosens something to record"
		}
	}
	return ""
}

// tighter reports whether limit b is at least as strict as a. dir is 1 for
// a lowest value and -1 for a highest.
func tighter(a, b *float64, dir float64) bool {
	return a == nil || b != nil && *b*dir >= *a*dir
}
