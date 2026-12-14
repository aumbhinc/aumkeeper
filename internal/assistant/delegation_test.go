package assistant

import (
	"context"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

type fakeLedger struct {
	decided     []repository.DelegationRequest
	recorded    []string
	allow       bool
	recordAllow bool // a misbehaving ledger that answers Record with an allowance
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
	if f.recordAllow {
		return repository.DelegationDecision{Outcome: domain.DelegationAllowed}, nil
	}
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

	// Even a ledger that answers Record with an allowance cannot turn a
	// failed preflight or a high-authority request into one.
	for _, req := range []repository.DelegationRequest{
		{Kind: "reorder", Amount: 1001, RequestKey: "k"},
		{Kind: "payroll_release", RequestKey: "k"},
	} {
		d, err := p.Authorize(ctx, &fakeLedger{recordAllow: true}, owner, req, now)
		if err == nil || d.Allowed() || d.Outcome != "" {
			t.Fatalf("%+v came back %+v %v", req, d, err)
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

// Review of #711, end to end: key K allowed earlier; the actor is later
// demoted so the static preflight fails. Authorize must deny, not hand
// back the old allowance.
func TestAuthorizePreflightFailureAfterAllowedKey(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	u, err := accounts.UpsertUser(ctx, "authorize-k@example.test")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Authorize"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	store := repository.NewDelegations(repos)
	if _, err := store.CreatePolicy(ctx, ws.ID, u.ID, repository.DelegationPolicyInput{
		Kind: "reorder", PerActionLimit: 500, Budget: 5000, Period: domain.DelegationDaily, ExpiresAt: now.Add(time.Hour),
	}, now); err != nil {
		t.Fatal(err)
	}
	p := ActionPolicy{WorkspaceID: ws.ID, MaxSpendCents: 500, AllowedActions: map[string]bool{"reorder": true}}
	req := repository.DelegationRequest{Kind: "reorder", Amount: 300, RequestKey: "K"}
	owner := Actor{WorkspaceID: ws.ID, UserID: u.ID, Role: domain.RoleOwner}
	if d, err := p.Authorize(ctx, store, owner, req, now); err != nil || !d.Allowed() {
		t.Fatalf("first: %+v %v", d, err)
	}
	for name, tc := range map[string]struct {
		p     ActionPolicy
		actor Actor
	}{
		"demoted":      {p, Actor{WorkspaceID: ws.ID, UserID: u.ID, Role: domain.RoleMember}},
		"limit lower":  {ActionPolicy{WorkspaceID: ws.ID, MaxSpendCents: 100, AllowedActions: p.AllowedActions}, owner},
		"same request": {p, owner},
	} {
		d, err := tc.p.Authorize(ctx, store, tc.actor, req, now)
		if d.Allowed() {
			t.Fatalf("%s: replayed key authorised again: %+v %v", name, d, err)
		}
	}
	// Demoted in the database while the session still says owner: the
	// stored role decides, so a fresh request is not allowed.
	if _, err := pool.Exec(ctx, "UPDATE workspace_members SET role='member' WHERE workspace_id=$1 AND user_id=$2", ws.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	stale := repository.DelegationRequest{Kind: "reorder", Amount: 100, RequestKey: "K2"}
	if d, err := p.Authorize(ctx, store, owner, stale, now); err != nil || d.Allowed() || d.Reason != repository.DelegationReasonRole {
		t.Fatalf("stale owner session: %+v %v", d, err)
	}
	var spent int64
	if err := pool.QueryRow(ctx, "SELECT spent_cents FROM delegation_spend WHERE workspace_id=$1", ws.ID).Scan(&spent); err != nil || spent != 300 {
		t.Fatalf("spent %d %v", spent, err)
	}
}
