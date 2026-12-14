package assistant

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeLedger struct {
	decided  []repository.DelegationRequest
	recorded []string
	allow    bool
}

func (f *fakeLedger) Decide(_ context.Context, ws, user int, req repository.DelegationRequest, _ time.Time) (repository.DelegationDecision, error) {
	f.decided = append(f.decided, req)
	if f.allow {
		return repository.DelegationDecision{Outcome: domain.DelegationAllowed, Reason: repository.DelegationReasonPolicy}, nil
	}
	return repository.DelegationDecision{Outcome: domain.DelegationEscalated, Reason: repository.DelegationReasonNoPolicy}, nil
}

func (f *fakeLedger) Record(_ context.Context, ws, user int, req repository.DelegationRequest, outcome, reason string) (repository.DelegationDecision, error) {
	f.recorded = append(f.recorded, outcome+"/"+reason)
	return repository.DelegationDecision{Outcome: outcome, Reason: reason}, nil
}

func TestActionPolicyAuthorize(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	p := ActionPolicy{WorkspaceID: 7, MaxSpendCents: 1000, AllowedActions: map[string]bool{"reorder": true, "payroll_release": true}}
	owner := Actor{WorkspaceID: 7, UserID: 1, Role: domain.RoleOwner}

	// High-authority kinds escalate even when the static allowlist names
	// them, and the policy store is never asked.
	l := &fakeLedger{allow: true}
	d, err := p.Authorize(ctx, l, owner, repository.DelegationRequest{Kind: "payroll_release", RequestKey: "k"}, now)
	if err != nil || d.Allowed() || len(l.decided) != 0 || l.recorded[0] != "escalated/high_authority" {
		t.Fatalf("high authority: %+v %v %+v", d, err, l)
	}

	// Static preflight failures are denied and recorded, never decided.
	for _, tc := range []struct {
		actor Actor
		req   repository.DelegationRequest
	}{
		{Actor{WorkspaceID: 7, UserID: 2, Role: domain.RoleMember}, repository.DelegationRequest{Kind: "reorder", RequestKey: "k"}},
		{Actor{WorkspaceID: 8, UserID: 1, Role: domain.RoleOwner}, repository.DelegationRequest{Kind: "reorder", RequestKey: "k"}},
		{owner, repository.DelegationRequest{Kind: "refund", RequestKey: "k"}},
		{owner, repository.DelegationRequest{Kind: "reorder", Amount: 1001, RequestKey: "k"}},
	} {
		l := &fakeLedger{allow: true}
		d, err := p.Authorize(ctx, l, tc.actor, tc.req, now)
		if err != nil || d.Allowed() || len(l.decided) != 0 || len(l.recorded) != 1 || l.recorded[0] != "denied/preflight" {
			t.Fatalf("%+v: %+v %v %+v", tc, d, err, l)
		}
	}

	// Within the static ceiling the owner's policy decides.
	l = &fakeLedger{allow: true}
	if d, err := p.Authorize(ctx, l, owner, repository.DelegationRequest{Kind: "reorder", Amount: 1000, RequestKey: "k"}, now); err != nil || !d.Allowed() || len(l.decided) != 1 {
		t.Fatalf("covered: %+v %v", d, err)
	}
	l = &fakeLedger{}
	if d, _ := p.Authorize(ctx, l, owner, repository.DelegationRequest{Kind: "reorder", RequestKey: "k"}, now); d.Allowed() {
		t.Fatal("uncovered action allowed")
	}

	// No ledger or no workspace fails closed.
	if d, err := p.Authorize(ctx, nil, owner, repository.DelegationRequest{Kind: "reorder", RequestKey: "k"}, now); err == nil || d.Allowed() {
		t.Fatal("nil ledger allowed")
	}
	if d, err := p.Authorize(ctx, &fakeLedger{allow: true}, Actor{}, repository.DelegationRequest{Kind: "reorder", RequestKey: "k"}, now); err == nil || d.Allowed() {
		t.Fatal("no workspace allowed")
	}
}

// Aum's view of delegation can decide and record, nothing else: no method
// to create, widen, revoke or resume a policy may be added to it.
func TestDelegationLedgerCannotChangePolicy(t *testing.T) {
	typ := reflect.TypeFor[DelegationLedger]()
	var names []string
	for i := range typ.NumMethod() {
		names = append(names, typ.Method(i).Name)
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"Decide", "Record"}) {
		t.Fatalf("DelegationLedger methods = %v", names)
	}
	var _ DelegationLedger = (*repository.Delegations)(nil)
}
