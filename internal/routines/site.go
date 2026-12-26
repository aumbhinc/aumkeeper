package routines

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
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

// Nights are the answers to "Who works at night?". They change who does
// what and when, never whether a rule or people's safety is met.
var Nights = []struct{ Key, Name string }{
	{NightOne, "One person, alone"},
	{NightTwo, "Two or more people"},
	{NightClosed, "Nobody, we close at night"},
}

// Keys of Nights, kept in Site.Has beside the features.
const (
	NightOne    = "night_one"
	NightTwo    = "night_two"
	NightClosed = "night_closed"
)

// ErrNoNight means nobody has said who works at night.
var ErrNoNight = errors.New("say who works at night")

// Night is the answer, or "" while nobody has given one.
func (s Site) Night() string {
	for _, n := range Nights {
		if slices.Contains(s.Has, n.Key) {
			return n.Key
		}
	}
	return ""
}

// KitchenOff is the step of the handover to a clerk who is alone, in a store
// that cooks.
const KitchenOff = "Fryers and gas are off, or a cook stays"

// CheckIn is the key of the round in which a clerk who is alone says they
// are fine. Managers hear at once when it is late.
const CheckIn = "night-check-in"

// Alone lists what a clerk who is alone at night cannot safely do in a set:
// work away from the counter that comes up, or is still waiting, when only
// they are there, and a kitchen that stays open. The night is the shift that
// covers 3 in the morning. What has half a day or more to be done waits for daylight.
func Alone(list []Template, set Settings, loc *time.Location) []string {
	if len(set.ShiftStarts) == 0 {
		return nil
	}
	night := set.NightShift()
	var out []string
	if k := set.Kitchen; k != nil {
		// A cook may close up in the first two hours, once the owner has
		// confirmed that one stays: see CookStays.
		late := (k.To - night.From + 24*60) % (24 * 60)
		if k.From == k.To || inside(night, k.From) || CookStays(set) && late > 2*60 {
			out = append(out, "The kitchen is open while one person is alone. Say that two people work, or change the kitchen hours")
		}
	}
	from := time.Date(2027, 1, 4, 0, 0, 0, 0, loc) // a plain week, no clock change
	for _, t := range list {
		c, err := ParseCadence(t.Cadence)
		if err == nil && t.Key == CheckIn && !c.covers(night, set) {
			out = append(out, fmt.Sprintf("%s: the check-ins do not cover the whole night shift, %s to %s. For how often, write every 2 hours night", t.Title, clock(night.From), clock(night.To)))
			continue
		}
		if err != nil || !t.Away || c.Unit == OnEvent || strings.EqualFold(t.Role, "Owner") || t.Due() >= 12*time.Hour || c.Missing(set) != nil {
			continue
		}
		for _, at := range c.Next(from, 120, loc, set) {
			if at.After(from.AddDate(0, 0, 40)) {
				break
			}
			m := at.In(loc).Hour()*60 + at.In(loc).Minute()
			untilNight := (night.From - m + 24*60) % (24 * 60)
			if inside(night, m) || int(t.Due().Minutes()) > untilNight {
				out = append(out, fmt.Sprintf("%s, at %02d:%02d", t.Title, m/60, m%60))
				break
			}
		}
	}
	return out
}

// covers reports whether c comes back all through the night: from its first
// minute to its last there is never more than one gap without a round, and
// no gap is longer than 4 hours.
func (c Cadence) covers(night Window, set Settings) bool {
	if c.Unit != Minutes {
		return false
	}
	w, first := Window{}, 0
	if x := c.window(set); x != nil {
		w = *x
	}
	if c.Night {
		first = c.Every / 2
	}
	var at []int // minutes into the night
	for m := first; m < w.minutes(); m += c.Every {
		if inside(night, w.From+m) {
			at = append(at, (w.From+m-night.From+48*60)%(24*60))
		}
	}
	slices.Sort(at)
	last := 0
	for _, m := range append(at, night.minutes()) {
		if m-last > min(c.Every, 4*60) {
			return false
		}
		last = m
	}
	return true
}

// CookStays reports whether the kitchen is still open after the night shift
// starts. With one person at night a cook must then stay until it is closed.
func CookStays(set Settings) bool {
	return set.Kitchen != nil && set.Kitchen.From != set.Kitchen.To && inside(*set.Kitchen, set.NightShift().From)
}

// AtNight reports whether t falls in the business's night shift.
func AtNight(set Settings, t time.Time, loc *time.Location) bool {
	t = t.In(loc)
	return inside(set.NightShift(), t.Hour()*60+t.Minute())
}

// KitchenJob reports whether a job title is a kitchen job.
func KitchenJob(title string) bool {
	title = strings.ToLower(title)
	return slices.ContainsFunc([]string{"kitchen", "cook", "chef"}, func(w string) bool { return strings.Contains(title, w) })
}

func inside(w Window, m int) bool { return (m-w.From+24*60)%(24*60) < w.minutes() }

// CrewSteps are the steps a night crew adds. They give way to another
// crew's: "one of you stays at the counter" is no use to one person.
func CrewSteps() (steps, keys map[string]bool, err error) {
	all, err := staffing()
	steps, keys = map[string]bool{}, map[string]bool{}
	for _, s := range all {
		for _, c := range s.Change {
			for _, x := range c.AddSteps {
				steps[x] = true
			}
		}
		for _, t := range s.Add {
			keys[t.Key] = true
		}
	}
	return steps, keys, err
}

// Staffing is how a night crew changes a set.
type Staffing struct {
	Key    string       `json:"key"`
	Name   string       `json:"name"`
	Change []RuleChange `json:"change"`
	Add    []Template   `json:"add"`
	// Drop lists rounds that make no sense, because nobody is there.
	Drop []string `json:"drop,omitempty"`
}

//go:embed staffing/*.json
var staffingFiles embed.FS

var staffing = sync.OnceValues(func() (map[string]Staffing, error) {
	out := map[string]Staffing{}
	for _, key := range []string{NightOne, NightTwo, NightClosed} {
		data, err := staffingFiles.ReadFile("staffing/" + key + ".json")
		if err != nil {
			return nil, err
		}
		var s Staffing
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		out[key] = s
	}
	return out, nil
})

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
	add := func(list []Template) {
		for _, t := range list {
			if fits(t) {
				p.Routines = append(p.Routines, t)
			}
		}
	}
	// A crew may move recommended work. Nothing may loosen the rest.
	change := func(list []RuleChange, move bool) error {
		for _, c := range list {
			i := slices.IndexFunc(p.Routines, func(t Template) bool { return t.Key == c.Key })
			if i < 0 {
				continue // the site does not have it
			}
			t, err := c.apply(p.Routines[i], move && (site.Night() == NightClosed || !p.Routines[i].Required()))
			if err != nil {
				return fmt.Errorf("%s: %w", c.Key, err)
			}
			p.Routines[i] = t
		}
		return nil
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
		if err := change(j.Change, false); err != nil {
			return p, fmt.Errorf("%s: %w", key, err)
		}
		add(j.Add)
	}
	night := site.Night()
	if night == "" {
		p.Ask = append(p.Ask, "Who works at night. One person alone needs a different plan from two.")
		return p, nil
	}
	crews, err := staffing()
	if err != nil {
		return p, err
	}
	p.Routines = slices.DeleteFunc(p.Routines, func(t Template) bool { return slices.Contains(crews[night].Drop, t.Key) })
	if err := change(crews[night].Change, true); err != nil {
		return p, fmt.Errorf("%s: %w", night, err)
	}
	add(crews[night].Add)
	// The kitchen may close just as the clerk takes over, alone.
	if night == NightOne && (slices.Contains(site.Has, "kitchen") || slices.Contains(site.Has, "fryer")) {
		if i := slices.IndexFunc(p.Routines, func(t Template) bool { return t.Key == "night-setup" }); i >= 0 {
			p.Routines[i].Steps = slices.Insert(slices.Clone(p.Routines[i].Steps), 1, KitchenOff)
		}
	}
	return p, nil
}

// apply refuses to make a routine rarer or slower: a local rule may ask for
// more than the library, never excuse less. move lets a crew plan pick
// another time for recommended work.
func (c RuleChange) apply(t Template, move bool) (Template, error) {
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
	if move {
		return t, nil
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
	sameHours := (a.Window == nil) == (b.Window == nil) && (a.Window == nil || *a.Window == *b.Window) && a.Kitchen == b.Kitchen && a.Night == b.Night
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
