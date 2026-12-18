// Package aum runs Aum's typed tools (#641): a registry of tenant-scoped
// tools over the canonical services, and an executor that keeps a durable,
// idempotent record of every run.
//
// The rules:
//
//   - The actor comes from the session and is checked again against the
//     database on every run: a removed member or a changed role takes
//     effect at once. Model output never names the workspace or the user.
//   - Tools call the same services as the pages. Nothing here builds SQL
//     from model output; the only SQL is the execution record itself.
//   - A tool reads or prepares a draft. There is no tier for a write that
//     commits on its own: committing stays a person's approval (#567, #643)
//     or an owner's standing delegation (#695).
//   - Every run is stored under an idempotency key. A retry returns the
//     stored result; a key reused for something else is refused; a run cut
//     off by a crash is resumed only if the tool is safe to run again, and
//     otherwise reported as interrupted, never as done.
package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"

	"aumkeeper/internal/assistant"
)

// Actor is who is asking, from the session (assistant.Actor).
type Actor = assistant.Actor

// Tiers a registered tool may have.
const (
	// TierRead tools only read.
	TierRead = "read"
	// TierDraft tools prepare something a person must review and confirm;
	// nothing changes for the business until they do.
	TierDraft = "draft"
)

// Tool is one typed capability.
type Tool struct {
	// Name is stable and matches the action coverage manifest (#694).
	Name string
	Tier string
	// Rerunnable says the tool may run again after an interrupted run
	// without changing the business twice.
	Rerunnable bool
	// Specialists says an owner may grant this tool to a human specialist
	// who is not a member of the business (#643). Without it no grant can
	// name the tool.
	Specialists bool
	// Input declares the tool's input as a struct value, for example
	// RecordSaleInput{} (#909). Every request is checked against it before
	// the tool runs: see input.go for the rules and tags. nil means the
	// tool takes no fields, so only {} is accepted.
	Input any
	// Authorize decides from the actor alone, before any input is read.
	Authorize func(ctx context.Context, actor Actor) error
	// Run validates input strictly and calls the canonical service, scoped
	// to actor.WorkspaceID.
	Run func(ctx context.Context, actor Actor, input json.RawMessage) (json.RawMessage, error)
	// Verify re-reads what Run says it did from the service. Draft tools
	// must have one; a read tool's answer is its own evidence.
	Verify func(ctx context.Context, actor Actor, output json.RawMessage) error
}

// RoleSpecialist is the role an actor runs with under an owner's grant.
// Tools never see it unless they opted in with Specialists.
const RoleSpecialist = "specialist"

// Failure is an error the person can act on. Message is shown as is;
// Retryable says the same request may work later. Any other error a tool
// returns is stored as a retryable internal error, and its text is logged,
// not shown.
type Failure struct {
	Message   string
	Retryable bool
}

func (f *Failure) Error() string { return f.Message }

// Errors the executor returns before or instead of running a tool.
var (
	ErrUnknownTool = errors.New("aum: unknown tool")
	ErrDenied      = errors.New("aum: not allowed")
	// ErrNotEntitled: the business's plan does not include Aum. It wraps
	// ErrDenied, so a caller that only knows ErrDenied still refuses.
	ErrNotEntitled = fmt.Errorf("%w: the business's plan does not include Aum", ErrDenied)
	ErrBadInput    = errors.New("aum: invalid input")
	ErrBadKey      = errors.New("aum: idempotency key must be 8 to 128 printable characters")
	ErrKeyReused   = errors.New("aum: idempotency key already used for a different request")
	ErrInProgress  = errors.New("aum: this request is still running")
	ErrNotFound    = errors.New("aum: no such execution")
	ErrBadGrant    = errors.New("aum: invalid access grant")
)

var toolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Registry is immutable after NewRegistry and safe for concurrent use.
type Registry struct {
	tools  map[string]Tool
	inputs map[string]*inputType
}

// NewRegistry checks and registers tools.
func NewRegistry(tools ...Tool) (*Registry, error) {
	r := &Registry{tools: make(map[string]Tool, len(tools)), inputs: make(map[string]*inputType, len(tools))}
	for _, t := range tools {
		switch {
		case !toolName.MatchString(t.Name):
			return nil, fmt.Errorf("aum: invalid tool name %q", t.Name)
		case t.Tier != TierRead && t.Tier != TierDraft:
			return nil, fmt.Errorf("aum: tool %q: tier %q is not read or draft", t.Name, t.Tier)
		case t.Authorize == nil || t.Run == nil:
			return nil, fmt.Errorf("aum: tool %q needs Authorize and Run", t.Name)
		case t.Tier == TierDraft && t.Verify == nil:
			return nil, fmt.Errorf("aum: draft tool %q needs Verify", t.Name)
		}
		if _, dup := r.tools[t.Name]; dup {
			return nil, fmt.Errorf("aum: tool %q registered twice", t.Name)
		}
		in, err := compileInput(t.Input)
		if err != nil {
			return nil, fmt.Errorf("aum: tool %q: %w", t.Name, err)
		}
		r.tools[t.Name] = t
		r.inputs[t.Name] = in
	}
	return r, nil
}

// Lookup returns the tool called name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	if r == nil {
		return Tool{}, false
	}
	t, ok := r.tools[name]
	return t, ok
}

// Names lists the registered tools, sorted.
func (r *Registry) Names() []string {
	var out []string
	if r != nil {
		for n := range r.tools {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
