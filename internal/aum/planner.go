package aum

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/assistant"
)

// The planner (#969) turns a person's words into a Plan for the objective
// engine. The model only drafts: it may use only the tools in the planner's
// catalog, its answer is decoded strictly and treated as untrusted, and the
// draft then goes through the same Plan.Normalize and Engine.Submit as a
// plan sent by hand. Nothing is planned without a model (fail closed), and
// nothing is planned for someone who is not a member of the business.

// Limits on what the planner accepts.
const (
	MinJob          = 3
	MaxJob          = 1000
	maxPlannedSteps = 10
	maxPlanAnswer   = 64 << 10
)

// PlannerTool is a tool the planner may offer the model: what it does and
// an example input, in the words the model reads.
type PlannerTool struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	Example string `json:"example_input"`
}

// PlanRequest is what the model sees.
type PlanRequest struct {
	Job      string
	Tools    []PlannerTool
	Business assistant.Business
}

// PlanModel drafts a plan. It returns the model's raw JSON answer, which the
// Planner validates; ErrPlanRefused means the model declined.
type PlanModel interface {
	DraftPlan(ctx context.Context, req PlanRequest) (json.RawMessage, error)
}

// ErrPlanRefused is returned by a PlanModel that declined the request.
var ErrPlanRefused = errors.New("aum: the model declined to plan")

// ErrNoPlanner means no model is configured, so nothing can be planned.
var ErrNoPlanner = errors.New("aum: no planner is configured")

// DefaultPlannerCatalog is every tool the planner may use today. A tool is
// offered only once it is listed here, so a new tool is never planned with
// by accident.
func DefaultPlannerCatalog() []PlannerTool {
	return []PlannerTool{{
		Name: ToolReorderList,
		Purpose: "Read only. Lists the business's active products that are out of stock or at or below their reorder level, " +
			"with stock on hand, reorder level, how far below it each is, and unit cost (for owners and admins). " +
			"Use it to review inventory and prepare a replenishment plan. It orders nothing and changes nothing.",
		Example: `{"limit":50}`,
	}, {
		Name: ToolExpenseReview,
		Purpose: "Read only; owners and admins. Compares each expense account's spending in a finished month (default: last month) " +
			"with its average over the months before (default 3), from the posted books, and flags accounts that rose and the largest costs. " +
			"Use it to analyze expenses and find where to look for savings. It changes nothing.",
		Example: `{"month":"","compare_months":3}`,
	}}
}

// Planner drafts plans with Model from Catalog, checked against Tools.
type Planner struct {
	Model   PlanModel
	Tools   *Registry
	Catalog []PlannerTool
}

// draftStep and draftPlan are the model's answer, as the Claude adapter's
// schema asks for it. Input is JSON in a string, so the schema stays fixed
// whatever tools are offered.
type draftStep struct {
	Ref      string   `json:"ref"`
	Tool     string   `json:"tool"`
	Input    string   `json:"input_json"`
	After    []string `json:"after"`
	Approval bool     `json:"approval"`
}

type draftPlan struct {
	Title       string      `json:"title"`
	Unsupported string      `json:"unsupported"`
	Steps       []draftStep `json:"steps"`
}

// cannotPlan is the message for a job no offered tool can do. It never
// repeats the model's words.
func (p *Planner) cannotPlan() *PlanError {
	var can []string
	for _, t := range p.catalog() {
		can = append(can, t.Name)
	}
	sort.Strings(can)
	return &PlanError{Message: "Aum can't do that job yet. Aum sessions can use: " + strings.Join(can, ", ") +
		". Try describing the job in other words, or do it on its page."}
}

func (p *Planner) catalog() []PlannerTool {
	var out []PlannerTool
	for _, t := range p.Catalog {
		if _, ok := p.Tools.Lookup(t.Name); ok {
			out = append(out, t)
		}
	}
	return out
}

// CheckJob trims a person's words and checks their length.
func CheckJob(job string) (string, error) {
	job = strings.TrimSpace(job)
	n := utf8.RuneCountInString(job)
	switch {
	case !utf8.ValidString(job):
		return "", &PlanError{Message: "Describe the job in plain text."}
	case n < MinJob:
		return "", &PlanError{Message: "Describe the job Aum should do."}
	case n > MaxJob:
		return "", &PlanError{Message: fmt.Sprintf("Keep the job under %d characters.", MaxJob)}
	}
	return job, nil
}

// Draft asks the model for a plan for business b's job and validates it. The result has
// been through Plan.Normalize. A *PlanError is a message for the person.
func (p *Planner) Draft(ctx context.Context, b assistant.Business, job string) (Plan, error) {
	if p == nil || p.Model == nil || p.Tools == nil {
		return Plan{}, ErrNoPlanner
	}
	job, err := CheckJob(job)
	if err != nil {
		return Plan{}, err
	}
	offered := p.catalog()
	if len(offered) == 0 {
		return Plan{}, p.cannotPlan()
	}
	raw, err := p.Model.DraftPlan(ctx, PlanRequest{Job: job, Tools: offered, Business: b})
	if errors.Is(err, ErrPlanRefused) {
		return Plan{}, p.cannotPlan()
	}
	if err != nil {
		return Plan{}, err
	}
	return p.fromDraft(raw, job, offered)
}

// fromDraft checks the model's answer. Anything outside the catalog, or not
// in the exact shape asked for, is refused rather than repaired.
func (p *Planner) fromDraft(raw json.RawMessage, job string, offered []PlannerTool) (Plan, error) {
	invalid := &PlanError{Message: "Aum couldn't make a plan for that. Try describing the job in other words."}
	if len(raw) == 0 || len(raw) > maxPlanAnswer || !utf8.Valid(raw) {
		return Plan{}, invalid
	}
	var d draftPlan
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil || dec.More() {
		return Plan{}, invalid
	}
	if strings.TrimSpace(d.Unsupported) != "" || len(d.Steps) == 0 {
		return Plan{}, p.cannotPlan()
	}
	if len(d.Steps) > maxPlannedSteps {
		return Plan{}, invalid
	}
	allowed := map[string]bool{}
	for _, t := range offered {
		allowed[t.Name] = true
	}
	plan := Plan{Title: planTitle(d.Title, job)}
	tools := 0
	for _, s := range d.Steps {
		step := Step{Ref: s.Ref, After: s.After, Approval: s.Approval}
		switch {
		case s.Approval && s.Tool == "" && strings.TrimSpace(s.Input) == "":
		case !s.Approval && allowed[s.Tool]:
			in := strings.TrimSpace(s.Input)
			if in == "" {
				in = "{}"
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal([]byte(in), &obj); err != nil {
				return Plan{}, invalid
			}
			step.Tool, step.Input = s.Tool, json.RawMessage(in)
			tools++
		default:
			// A tool outside the catalog, or a step that is both.
			return Plan{}, invalid
		}
		plan.Steps = append(plan.Steps, step)
	}
	if tools == 0 {
		return Plan{}, p.cannotPlan()
	}
	plan, err := plan.Normalize(p.Tools)
	if err != nil {
		var pe *PlanError
		if errors.As(err, &pe) {
			return Plan{}, invalid
		}
		return Plan{}, err
	}
	return plan, nil
}

// planTitle is the model's title if it is usable, else the person's words,
// cut to the engine's limit.
func planTitle(title, job string) string {
	t := strings.Join(strings.Fields(title), " ")
	if t == "" {
		t = strings.Join(strings.Fields(job), " ")
	}
	if r := []rune(t); len(r) > maxTitle {
		t = strings.TrimSpace(string(r[:maxTitle-1])) + "…"
	}
	return t
}

// StartFromWords plans job with planner and submits it as actor, under key.
// Membership is checked before the model is asked, so a stranger costs no
// model call; Submit then checks each step's tool for the person as usual.
func (e *Engine) StartFromWords(ctx context.Context, actor Actor, key, job string, planner *Planner) (Objective, []Task, bool, error) {
	if !validKey(key) || len(key) > 100 {
		return Objective{}, nil, false, ErrBadKey
	}
	member, err := e.member(ctx, actor)
	if err != nil {
		return Objective{}, nil, false, err
	}
	if e.Claims == nil {
		return e.startFromWords(ctx, actor, member, key, job, planner)
	}
	// Two sends of one form that arrive together both find the key unused,
	// so one claims it first (#1577).
	var (
		ran     bool
		obj     Objective
		tasks   []Task
		created bool
		planErr error
	)
	_, err = e.Claims.once(ctx, member, claimPlan, key, json.RawMessage(`{}`), planLease,
		func(ctx context.Context) (json.RawMessage, error) {
			ran = true
			obj, tasks, created, planErr = e.startFromWords(ctx, actor, member, key, job, planner)
			if planErr != nil {
				return nil, &Failure{Message: "Not planned."}
			}
			return json.RawMessage(`{}`), nil
		})
	switch {
	case ran:
		return obj, tasks, created, planErr
	case err != nil:
		return Objective{}, nil, false, err
	}
	return Objective{}, nil, false, ErrKeyReused
}

// planLease bounds drafting and saving one plan; past it, after a crash,
// the same form may be planned again.
const planLease = time.Minute

func (e *Engine) startFromWords(ctx context.Context, actor, member Actor, key, job string, planner *Planner) (Objective, []Task, bool, error) {
	// A form already sent cannot start a second session, so asking the model
	// again would buy nothing (#1473).
	used, err := e.Store.KeyUsed(ctx, member.WorkspaceID, key)
	if err != nil {
		return Objective{}, nil, false, err
	}
	if used {
		return Objective{}, nil, false, ErrKeyReused
	}
	plan, err := planner.Draft(ctx, actor.Business, job)
	if err != nil {
		return Objective{}, nil, false, err
	}
	return e.Submit(ctx, actor, key, plan)
}
