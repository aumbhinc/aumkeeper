package aum

// Membership is read from the database at every direct tool call (#910),
// so a person removed from a business, or demoted, is refused at their very
// next request even while their session still says otherwise. Objectives
// get the same check at each step: see TestRemovedMemberStopsAtTheNextStep
// and TestObjectiveAuthorityAndTenantBoundaries. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"aumkeeper/internal/domain"
)

func TestDirectCallsRecheckMembership(t *testing.T) {
	f := newFixture(t, "aum_membership")
	ctx := context.Background()

	var probeRuns, adminRuns atomic.Int32
	probe := Tool{
		Name: "probe", Tier: TierRead,
		Authorize: func(_ context.Context, a Actor) error {
			switch a.Role {
			case domain.RoleOwner, domain.RoleAdmin, domain.RoleMember:
				return nil
			}
			return ErrDenied
		},
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			probeRuns.Add(1)
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	adminOnly := Tool{
		Name: "admin_probe", Tier: TierRead,
		Authorize: func(_ context.Context, a Actor) error {
			if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin {
				return nil
			}
			return ErrDenied
		},
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			adminRuns.Add(1)
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	ex := f.executor(t, probe, adminOnly)
	in := json.RawMessage(`{}`)
	executions := func() int {
		return f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1`, f.a.ws)
	}

	// A member runs a tool.
	member := f.a.asMember()
	if r, err := ex.Execute(ctx, member, "probe", "member-call-001", in); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("member call: %+v %v", r, err)
	}

	// They are removed from the business. Their session still names it and
	// still says "member", but nothing more runs for them.
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Execute(ctx, member, "probe", "member-call-002", in); !errors.Is(err, ErrDenied) {
		t.Errorf("new call after removal: %v", err)
	}
	// Not even a replay of their own earlier request, which would hand back
	// the stored result without running the tool.
	if r, err := ex.Execute(ctx, member, "probe", "member-call-001", in); !errors.Is(err, ErrDenied) {
		t.Errorf("replay after removal: %+v %v", r, err)
	}
	if _, err := ex.Status(ctx, member, "member-call-001"); !errors.Is(err, ErrDenied) {
		t.Errorf("status after removal: %v", err)
	}
	if _, err := ex.Cancel(ctx, member, "member-call-001"); !errors.Is(err, ErrDenied) {
		t.Errorf("cancel after removal: %v", err)
	}
	// Claiming to be the owner does not help: the role comes from the
	// database, not the caller.
	posing := Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, posing, "probe", "member-call-003", in); !errors.Is(err, ErrDenied) {
		t.Errorf("removed member posing as owner: %v", err)
	}
	if probeRuns.Load() != 1 || executions() != 1 {
		t.Errorf("refused calls ran or left records: runs %d, executions %d", probeRuns.Load(), executions())
	}

	// Membership is read fresh, not cached: added back, they can work again.
	if _, err := f.pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	// Their session still says "member"; the database says admin.
	if r, err := ex.Execute(ctx, member, "admin_probe", "member-call-004", in); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("re-added as admin: %+v %v", r, err)
	}

	// Demoted to member, the admin-only tool is refused at the next call
	// even though the session still says admin.
	if _, err := f.pool.Exec(ctx, `UPDATE workspace_members SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	asAdmin := Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleAdmin}
	if _, err := ex.Execute(ctx, asAdmin, "admin_probe", "member-call-005", in); !errors.Is(err, ErrDenied) {
		t.Errorf("demoted admin ran an admin-only tool: %v", err)
	}
	if adminRuns.Load() != 1 {
		t.Errorf("admin tool ran %d times, want 1", adminRuns.Load())
	}
	// Tools members may use still work for them.
	if r, err := ex.Execute(ctx, member, "probe", "member-call-006", in); err != nil || r.Status != StatusSucceeded {
		t.Errorf("member call after demotion: %+v %v", r, err)
	}

	// Membership of one business never counts in another.
	other := Actor{WorkspaceID: f.b.ws, UserID: f.a.member.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, other, "probe", "member-call-007", in); !errors.Is(err, ErrDenied) {
		t.Errorf("member of A ran a tool in B: %v", err)
	}
}
