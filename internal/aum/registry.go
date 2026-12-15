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
//   - A tool reads or prepares a draft. The only tier that commits on its
//     own is routine (#695), and only inside an owner's standing delegation:
//     the executor asks the ledger first, and anything the policy does not
//     clearly cover goes back to the owner unrun. Everything else commits
//     only by a person's approval (#567, #643).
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
	"aumkeeper/internal/money"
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
	// TierRoutine tools commit a low-risk, repeatable action for the
	// business, but only when the owner's standing delegation (#695) covers
	// this exact request. Without a covering policy the tool does not run
	// and the request is returned as needing the owner's approval.
	TierRoutine = "routine"
)

// Delegated is what a routine request amounts to, for the ledger: the
// kind of action, its scope and what it spends. Tools derive it from
// server records, never from model output.
type Delegated struct {
	// Kind is on domain.DelegableKinds ("reorder", "supplier_payment",
	// "customer_reminder", optionally with a ".sub" suffix).
	Kind string
	// Scope narrows the policy that may cover it; "" for none.
	Scope string
	// Amount is what the action spends; 0 when it spends nothing.
	Amount money.Cents
}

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
	// Delegation, required for routine tools only, says what a request
	// would do (kind, scope, amount) from the actor's own server records
	// and the strictly parsed input. The executor decides it against the
	// workspace's standing policies before Run is called.
	Delegation func(ctx context.Context, actor Actor, input json.RawMessage) (Delegated, error)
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
	tools map[string]Tool
}

// NewRegistry checks and registers tools.
func NewRegistry(tools ...Tool) (*Registry, error) {
	r := &Registry{tools: make(map[string]Tool, len(tools))}
	for _, t := range tools {
		switch {
		case !toolName.MatchString(t.Name):
			return nil, fmt.Errorf("aum: invalid tool name %q", t.Name)
		case t.Tier != TierRead && t.Tier != TierDraft && t.Tier != TierRoutine:
			return nil, fmt.Errorf("aum: tool %q: tier %q is not read, draft or routine", t.Name, t.Tier)
		case t.Authorize == nil || t.Run == nil:
			return nil, fmt.Errorf("aum: tool %q needs Authorize and Run", t.Name)
		case t.Tier == TierDraft && t.Verify == nil:
			return nil, fmt.Errorf("aum: draft tool %q needs Verify", t.Name)
		case t.Tier == TierRoutine && (t.Verify == nil || t.Delegation == nil):
			return nil, fmt.Errorf("aum: routine tool %q needs Delegation and Verify", t.Name)
		case t.Tier == TierRoutine && t.Specialists:
			return nil, fmt.Errorf("aum: routine tool %q cannot be granted to specialists", t.Name)
		case t.Tier != TierRoutine && t.Delegation != nil:
			return nil, fmt.Errorf("aum: tool %q has Delegation but is not routine", t.Name)
		}
		if _, dup := r.tools[t.Name]; dup {
			return nil, fmt.Errorf("aum: tool %q registered twice", t.Name)
		}
		r.tools[t.Name] = t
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
