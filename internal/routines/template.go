package routines

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Categories group a package for the person reading it, in order.
var Categories = []struct{ Key, Name string }{
	{"forecourt", "Forecourt and fuel"},
	{"store", "Convenience store"},
	{"kitchen", "Kitchen"},
	{"cleaning", "Cleaning and sanitation"},
	{"food_safety", "Food safety"},
	{"maintenance", "Maintenance"},
	{"inventory", "Inventory and receiving"},
	{"cash", "Cash reconciliation"},
	{"security", "Security and incidents"},
	{"staff", "Staff management"},
	{"service", "Customer service"},
	{"online", "Online ordering"},
	{"finance", "Financial performance"},
	{"compliance", "Regulatory compliance"},
}

// CategoryName is the heading for a category key, or "".
func CategoryName(key string) string {
	for _, c := range Categories {
		if c.Key == key {
			return c.Name
		}
	}
	return ""
}

// Departments a routine can belong to.
var Departments = []string{"forecourt", "store", "kitchen", "maintenance", "management"}

// Priorities, lowest first: the same four tasks use.
var Priorities = []string{"low", "medium", "high", "critical"}

// AnyoneOnShift is the assignee when no role is named.
const AnyoneOnShift = "anyone on shift"

// Proof kinds.
const (
	ProofPhoto       = "photo"
	ProofTemperature = "temperature" // degrees Fahrenheit
	ProofNumber      = "number"
	ProofNote        = "note"
)

// Proof is something the person must record before the work counts as
// done. A reading outside Min and Max is saved as it is and flagged.
type Proof struct {
	Kind  string   `json:"kind"`
	Label string   `json:"label"`
	Min   *float64 `json:"min,omitempty"`
	Max   *float64 `json:"max,omitempty"`
}

// OutOfRange reports whether a reading breaks the limits.
func (p Proof) OutOfRange(v float64) bool {
	return p.Min != nil && v < *p.Min || p.Max != nil && v > *p.Max
}

// Template is one routine an owner can switch on.
type Template struct {
	Key        string   `json:"key"`
	Title      string   `json:"title"`
	Category   string   `json:"category"`
	Department string   `json:"department"`
	Role       string   `json:"role"` // a job, never a person; AnyoneOnShift
	Location   string   `json:"location,omitempty"`
	Priority   string   `json:"priority"`
	Cadence    string   `json:"cadence"`
	DueMinutes int      `json:"due_minutes,omitempty"` // 0 uses Cadence.DefaultDue
	Steps      []string `json:"steps"`
	Proof      []Proof  `json:"proof,omitempty"`
	// Approval sends finished work to an owner or admin to check.
	Approval bool `json:"approval,omitempty"`
	// Off means it is offered but starts paused.
	Off bool `json:"off,omitempty"`
	// Basis says whether a rule requires this or it is good practice. It is
	// never guessed: BasisLaw and BasisStandard must name their Source.
	Basis string `json:"basis,omitempty"`
	// Minutes is an estimate of the work, for planning only.
	Minutes int `json:"minutes,omitempty"`
	// Away means the person cannot serve customers meanwhile.
	Away bool `json:"away,omitempty"`
	// People is how many it takes; 0 means one.
	People int `json:"people,omitempty"`
	// Needs are site features (see Features) without which it is pointless.
	// "alcohol|tobacco" means either.
	Needs []string `json:"needs,omitempty"`
	// Qualified is the training someone must have first, in plain words.
	Qualified string `json:"qualified,omitempty"`
	// Source names the public rule a limit or interval comes from.
	Source string `json:"source,omitempty"`
	// Confirm is what the owner must check for their own site first.
	Confirm string `json:"confirm,omitempty"`
}

// Why a routine exists. An empty Basis is BasisAdvice.
const (
	BasisLaw      = "law"      // a federal, state or local rule requires it
	BasisStandard = "standard" // a published safety standard or code calls for it
	BasisSafety   = "safety"   // it protects life; no rule is quoted for it
	BasisAdvice   = "advice"   // good practice; the owner decides
)

// Required reports whether an owner should be stopped before dropping it.
func (t Template) Required() bool {
	return t.Basis == BasisLaw || t.Basis == BasisStandard || t.Basis == BasisSafety
}

// Limits for a template.
const (
	TitleMax = 120
	StepMax  = 200
	StepsMax = 15
	ProofMax = 6
)

// Due is how long after it appears the work is due.
func (t Template) Due() time.Duration {
	if t.DueMinutes > 0 {
		return time.Duration(t.DueMinutes) * time.Minute
	}
	c, err := ParseCadence(t.Cadence)
	if err != nil {
		return 0
	}
	return c.DefaultDue()
}

// Validate checks a template from any source: the library, a spreadsheet
// or a draft by Aum all pass through here. It reports every problem.
func (t Template) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	text := func(what, s string, max int) {
		if strings.TrimSpace(s) == "" {
			add("%s is missing", what)
		} else if utf8.RuneCountInString(s) > max {
			add("%s is longer than %d characters", what, max)
		} else if strings.ContainsFunc(s, func(r rune) bool { return r < 32 }) {
			add("%s has a line break or control character", what)
		}
	}
	text("key", t.Key, 60)
	text("title", t.Title, TitleMax)
	text("role", t.Role, 60)
	if utf8.RuneCountInString(t.Location) > 60 {
		add("location is longer than 60 characters")
	}
	if CategoryName(t.Category) == "" {
		add("category %q is not one of the list", t.Category)
	}
	if !slices.Contains(Departments, t.Department) {
		add("department %q is not one of the list", t.Department)
	}
	if !slices.Contains(Priorities, t.Priority) {
		add("priority %q is not low, medium, high or critical", t.Priority)
	}
	c, err := ParseCadence(t.Cadence)
	if err != nil {
		errs = append(errs, err)
	} else if t.DueMinutes < 0 || t.DueMinutes > 60*24*60 {
		add("due time must be between 0 and 60 days")
	} else if t.DueMinutes > c.shortestGap() {
		add("it would come back before it is due")
	}
	if len(t.Steps) == 0 || len(t.Steps) > StepsMax {
		add("list 1 to %d steps", StepsMax)
	}
	for i, s := range t.Steps {
		text(fmt.Sprintf("step %d", i+1), s, StepMax)
	}
	switch t.Basis {
	case "", BasisAdvice, BasisSafety:
	case BasisLaw, BasisStandard:
		if t.Source == "" {
			add("it is called required but names no rule")
		}
	default:
		add("basis %q is not law, standard, safety or advice", t.Basis)
	}
	if t.Minutes < 0 || t.Minutes > 24*60 || t.People < 0 || t.People > 10 {
		add("the estimate of time or people is out of range")
	}
	for _, n := range t.Needs {
		for _, f := range strings.Split(n, "|") { // any of them will do
			if _, ok := Features[f]; !ok {
				add("site feature %q is not one of the list", f)
			}
		}
	}
	if len(t.Proof) > ProofMax {
		add("ask for at most %d kinds of proof", ProofMax)
	}
	photos := 0
	for _, p := range t.Proof {
		text("proof label", p.Label, 80)
		switch p.Kind {
		case ProofPhoto, ProofNote:
			if p.Min != nil || p.Max != nil {
				add("%s: only readings have limits", p.Label)
			}
			if p.Kind == ProofPhoto {
				photos++
			}
		case ProofTemperature, ProofNumber:
			for _, v := range []*float64{p.Min, p.Max} {
				if v != nil && (math.IsNaN(*v) || math.Abs(*v) > 1e9) {
					add("%s: that limit is not a usable number", p.Label)
				}
			}
			if p.Min != nil && p.Max != nil && *p.Min > *p.Max {
				add("%s: the lowest is above the highest", p.Label)
			}
		default:
			add("proof %q is not photo, temperature, number or note", p.Kind)
		}
	}
	if photos > 1 {
		add("ask for one photo per routine")
	}
	return errors.Join(errs...)
}
