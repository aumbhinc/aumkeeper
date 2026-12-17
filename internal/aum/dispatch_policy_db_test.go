package aum

// Role and plan entitlement at every tool dispatch (#911). Each run is
// checked, in order, for membership (#910), the tool's role rule (or a
// live owner's grant for a specialist) and the business's plan, all read
// fresh. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// ownerOnlyProbe is a read tool for owners and admins, counting its runs.
func ownerOnlyProbe(runs *atomic.Int32) Tool {
	return Tool{
		Name: "owner_probe", Tier: TierRead, Rerunnable: true,
		Authorize: func(_ context.Context, a Actor) error {
			if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin {
				return nil
			}
			return ErrDenied
		},
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			runs.Add(1)
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
}

// Staff vs owner: a tool's role rule is applied at dispatch with the role
// from the database, whatever the session claims.
func TestDispatchChecksRole(t *testing.T) {
	f := newFixture(t, "aum_dispatch_role")
	ctx := context.Background()
	var runs atomic.Int32
	ex := f.executor(t, ownerOnlyProbe(&runs))
	in := json.RawMessage(`{}`)
	executions := func() int {
		return f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'owner_probe'`, f.a.ws)
	}

	// The owner may run it.
	if r, err := ex.Execute(ctx, f.a.asOwner(), "owner_probe", "role-owner-001", in); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("owner: %+v %v", r, err)
	}
	// Staff (a member) may not, neither as themselves nor claiming to be
	// the owner in their session, and not by replaying the owner's key.
	staff := f.a.asMember()
	if _, err := ex.Execute(ctx, staff, "owner_probe", "role-staff-001", in); !errors.Is(err, ErrDenied) {
		t.Errorf("staff ran an owner tool: %v", err)
	}
	posing := Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, posing, "owner_probe", "role-staff-002", in); !errors.Is(err, ErrDenied) {
		t.Errorf("staff claiming owner ran an owner tool: %v", err)
	}
	if r, err := ex.Execute(ctx, staff, "owner_probe", "role-owner-001", in); !errors.Is(err, ErrDenied) {
		t.Errorf("staff replayed the owner's run: %+v %v", r, err)
	}
	// Staff may still run tools meant for them.
	if r, err := ex.Execute(ctx, staff, ToolRecordSale, "role-staff-003", saleInput(f.a.tea.ID, 1)); err != nil || r.Status != StatusSucceeded {
		t.Errorf("staff record_sale: %+v %v", r, err)
	}
	// Promoted to admin in the database, the same session may run it.
	if _, err := f.pool.Exec(ctx, `UPDATE workspace_members SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	if r, err := ex.Execute(ctx, staff, "owner_probe", "role-staff-004", in); err != nil || r.Status != StatusSucceeded {
		t.Errorf("promoted admin: %+v %v", r, err)
	}
	if runs.Load() != 2 || executions() != 2 {
		t.Errorf("owner tool ran %d times with %d records, want 2 and 2", runs.Load(), executions())
	}
}

// Free vs paid: the plan is read at every dispatch, so a downgrade stops
// the next run and an upgrade allows it, with nothing run or recorded for a
// refused call. A failed plan lookup refuses too.
func TestDispatchChecksPlan(t *testing.T) {
	f := newFixture(t, "aum_dispatch_plan")
	ctx := context.Background()
	var runs atomic.Int32
	ex := f.executor(t, ownerOnlyProbe(&runs))
	plans := &fakePlans{off: map[int]bool{}}
	ex.Plans = plans
	in := json.RawMessage(`{}`)
	owner := f.a.asOwner()
	executions := func(ws int) int {
		return f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1`, ws)
	}

	// Paid: it runs.
	if r, err := ex.Execute(ctx, owner, "owner_probe", "plan-paid-0001", in); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("paid: %+v %v", r, err)
	}

	// Free: refused before anything runs or is recorded, for a new
	// request, for a replay of a stored one, and for a specialist's tool.
	plans.set(f.a.ws, false)
	if _, err := ex.Execute(ctx, owner, "owner_probe", "plan-free-0001", in); !errors.Is(err, ErrNotEntitled) || !errors.Is(err, ErrDenied) {
		t.Errorf("free: %v, want ErrNotEntitled (an ErrDenied)", err)
	}
	if r, err := ex.Execute(ctx, owner, "owner_probe", "plan-paid-0001", in); !errors.Is(err, ErrNotEntitled) {
		t.Errorf("replay on free: %+v %v", r, err)
	}
	if _, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "plan-free-0002", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrNotEntitled) {
		t.Errorf("staff record_sale on free: %v", err)
	}
	if runs.Load() != 1 || executions(f.a.ws) != 1 {
		t.Errorf("refused calls ran or left records: runs %d, executions %d", runs.Load(), executions(f.a.ws))
	}
	// The business can still see and stop its own work.
	if r, err := ex.Status(ctx, owner, "plan-paid-0001"); err != nil || r.Status != StatusSucceeded {
		t.Errorf("status on free: %+v %v", r, err)
	}

	// The plan is per business: B, still paid, is unaffected.
	if r, err := ex.Execute(ctx, f.b.asOwner(), "owner_probe", "plan-b-000001", in); err != nil || r.Status != StatusSucceeded {
		t.Errorf("B on its own paid plan: %+v %v", r, err)
	}

	// Someone with no place in A learns nothing about its plan: they are
	// refused as an outsider, not as a business without Aum.
	outsider := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, outsider, "owner_probe", "plan-out-00001", in); !errors.Is(err, ErrDenied) || errors.Is(err, ErrNotEntitled) {
		t.Errorf("outsider: %v, want a plain ErrDenied", err)
	}
	// Nor does staff about an owner-only tool.
	if _, err := ex.Execute(ctx, f.a.asMember(), "owner_probe", "plan-staff-001", in); !errors.Is(err, ErrDenied) || errors.Is(err, ErrNotEntitled) {
		t.Errorf("staff on free: %v, want a plain ErrDenied", err)
	}

	// Upgraded again: the next call runs.
	plans.set(f.a.ws, true)
	if r, err := ex.Execute(ctx, owner, "owner_probe", "plan-paid-0002", in); err != nil || r.Status != StatusSucceeded {
		t.Errorf("after upgrade: %+v %v", r, err)
	}

	// The plan cannot be read: refused, not allowed, and nothing runs.
	plans.mu.Lock()
	plans.err = errors.New("db down")
	plans.mu.Unlock()
	before := runs.Load()
	if r, err := ex.Execute(ctx, owner, "owner_probe", "plan-err-00001", in); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("plan lookup failed: %+v %v, want a retryable error", r, err)
	}
	if runs.Load() != before {
		t.Error("ran while the plan could not be read")
	}

	// An executor wired without a plan check runs nothing (fail closed).
	bare := f.executor(t, ownerOnlyProbe(&runs))
	bare.Plans = nil
	if _, err := bare.Execute(ctx, owner, "owner_probe", "plan-nil-00001", in); !errors.Is(err, ErrNotEntitled) {
		t.Errorf("no plan check: %v", err)
	}
	if runs.Load() != before {
		t.Error("ran without a plan check")
	}
}

// Expired grant: a specialist's access ends when the owner's grant does,
// and a live grant still needs the business's plan to include Aum.
func TestDispatchChecksSpecialistGrantAndPlan(t *testing.T) {
	f := newFixture(t, "aum_dispatch_grant")
	ctx := context.Background()
	spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "specialist@dispatch.example")
	if err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	ex := f.executor(t, ownerOnlyProbe(&runs))
	plans := &fakePlans{off: map[int]bool{}}
	ex.Plans = plans
	clock := time.Now().Truncate(time.Second)
	ex.Now = func() time.Time { return clock }
	asSpec := Actor{WorkspaceID: f.a.ws, UserID: spec.ID, Role: domain.RoleOwner} // the session's claim is ignored

	if _, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: spec.ID, Tools: []string{ToolRecordSale},
		Consent: "Ring up phone orders for one day.", ExpiresAt: clock.Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	sales := func() int {
		return f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1 AND requested_by = $2`, f.a.ws, spec.ID)
	}

	// A live grant on a paid plan: the named tool runs.
	if r, err := ex.Execute(ctx, asSpec, ToolRecordSale, "grant-live-0001", saleInput(f.a.tea.ID, 1)); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("live grant: %+v %v", r, err)
	}
	// The grant does not reach a tool it does not name, whatever role the
	// session claims.
	if _, err := ex.Execute(ctx, asSpec, "owner_probe", "grant-live-0002", json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("specialist ran an owner tool: %v", err)
	}

	// The business drops to Free: the grant alone is not enough.
	plans.set(f.a.ws, false)
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "grant-free-0001", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrNotEntitled) {
		t.Errorf("live grant on free: %v", err)
	}
	plans.set(f.a.ws, true)

	// The grant expires: the next request, and a replay, are refused.
	clock = clock.Add(24*time.Hour + time.Second)
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "grant-gone-0001", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("expired grant: %v", err)
	}
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "grant-live-0001", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("replay after the grant expired: %v", err)
	}
	if n := sales(); n != 1 {
		t.Errorf("specialist runs recorded = %d, want 1", n)
	}
	if runs.Load() != 0 {
		t.Errorf("owner tool ran %d times for a specialist", runs.Load())
	}
}
