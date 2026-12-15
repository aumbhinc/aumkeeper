package aum

// Routine tools under the owner's standing delegation, against a real
// database (#695, AK-08). Skipped without TEST_DATABASE_URL; CI sets it.
//
// One ordered scenario, because each step relies on the state the one
// before left (a policy, a budget partly spent, a pause).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/money"
	"aumkeeper/internal/repository"
)

// probe is a routine tool that counts how many times it really ran. Its
// kind, scope and amount come from the input only because this is a test;
// real routine tools derive them from server records.
type probe struct{ runs atomic.Int32 }

type probeInput struct {
	Kind  string `json:"kind"`
	Scope string `json:"scope"`
	Cents int64  `json:"cents"`
}

func probeIn(kind, scope string, cents int64) json.RawMessage {
	b, _ := json.Marshal(probeInput{Kind: kind, Scope: scope, Cents: cents})
	return b
}

func (p *probe) tool() Tool {
	return Tool{
		Name: "routine_probe", Tier: TierRoutine,
		// Members pass the tool's own role check on purpose, so the
		// delegation layer is what has to stop them.
		Authorize: func(_ context.Context, a Actor) error {
			if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
				return nil
			}
			return ErrDenied
		},
		Delegation: func(_ context.Context, _ Actor, in json.RawMessage) (Delegated, error) {
			var v probeInput
			if err := strict(in, &v); err != nil {
				return Delegated{}, err
			}
			return Delegated{Kind: v.Kind, Scope: v.Scope, Amount: money.Cents(v.Cents)}, nil
		},
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			p.runs.Add(1)
			return json.RawMessage(`{"done":true}`), nil
		},
		Verify: func(context.Context, Actor, json.RawMessage) error { return nil },
	}
}

func TestRoutineStandingAuthority(t *testing.T) {
	f := newFixture(t, "aum_routine")
	ctx := context.Background()
	p := &probe{}
	ledger := repository.NewDelegations(repository.New(f.pool))
	ex := f.executor(t, p.tool())
	ex.Ledger = ledger
	now := time.Now()
	owner := f.a.asOwner()

	run := func(a Actor, key string, in json.RawMessage) (Result, error) {
		return ex.Execute(ctx, a, "routine_probe", key, in)
	}
	needsOwner := func(t *testing.T, r Result, err error, reason string) {
		t.Helper()
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if r.Status != StatusNeedsApproval || r.Reason != reason || r.ExecutionID != 0 {
			t.Fatalf("result = %+v, want needs_approval (%s) and no execution", r, reason)
		}
	}
	ranTimes := func(t *testing.T, want int32) {
		t.Helper()
		if got := p.runs.Load(); got != want {
			t.Fatalf("the tool really ran %d times, want %d", got, want)
		}
	}
	succeeded := func(t *testing.T, r Result, err error) {
		t.Helper()
		if err != nil || r.Status != StatusSucceeded || !r.Verified || r.Replayed {
			t.Fatalf("result = %+v, err = %v, want a fresh verified success", r, err)
		}
	}

	t.Run("default deny: no policy, no run", func(t *testing.T) {
		r, err := run(owner, "routine-nopolicy-1", probeIn("reorder", "", 1000))
		needsOwner(t, r, err, repository.DelegationReasonNoPolicy)
		ranTimes(t, 0)
	})

	t.Run("fails closed without a ledger", func(t *testing.T) {
		bare := f.executor(t, p.tool())
		if _, err := bare.Execute(ctx, owner, "routine_probe", "routine-bare-0001", probeIn("reorder", "", 100)); !errors.Is(err, ErrDenied) {
			t.Fatalf("err = %v, want ErrDenied", err)
		}
		ranTimes(t, 0)
	})

	var pol repository.DelegationPolicy
	t.Run("only the owner can set a policy, and never a high-authority one", func(t *testing.T) {
		in := repository.DelegationPolicyInput{Kind: "reorder", PerActionLimit: 5000, Budget: 12000,
			Period: domain.DelegationMonthly, ExpiresAt: now.Add(30 * 24 * time.Hour)}
		if _, err := ledger.CreatePolicy(ctx, f.a.ws, f.a.member.ID, in, now); !errors.Is(err, repository.ErrNotOwner) {
			t.Fatalf("member set a policy: %v", err)
		}
		if _, err := ledger.CreatePolicy(ctx, f.a.ws, f.b.owner.ID, in, now); !errors.Is(err, repository.ErrNotOwner) {
			t.Fatalf("another business's owner set a policy: %v", err)
		}
		for kind, want := range map[string]error{
			"payroll_release": repository.ErrHighAuthority,
			"major_spend":     repository.ErrHighAuthority,
			"wire_transfer":   repository.ErrNotDelegable,
		} {
			bad := in
			bad.Kind = kind
			if _, err := ledger.CreatePolicy(ctx, f.a.ws, f.a.owner.ID, bad, now); !errors.Is(err, want) {
				t.Fatalf("policy for %s: %v, want %v", kind, err, want)
			}
		}
		var err error
		if pol, err = ledger.CreatePolicy(ctx, f.a.ws, f.a.owner.ID, in, now); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a routine task runs with no owner approval", func(t *testing.T) {
		r, err := run(owner, "routine-run-0001", probeIn("reorder", "", 4000))
		succeeded(t, r, err)
		ranTimes(t, 1)
	})

	t.Run("emergency pause stops it at once, resume restores it", func(t *testing.T) {
		if err := ledger.SetPaused(ctx, f.a.ws, f.a.member.ID, true, now); !errors.Is(err, repository.ErrNotOwner) {
			t.Fatalf("member paused: %v", err)
		}
		if err := ledger.SetPaused(ctx, f.a.ws, f.a.owner.ID, true, now); err != nil {
			t.Fatal(err)
		}
		r, err := run(owner, "routine-paused-0001", probeIn("reorder", "", 100))
		needsOwner(t, r, err, repository.DelegationReasonPaused)
		ranTimes(t, 1)
		if err := ledger.SetPaused(ctx, f.a.ws, f.a.owner.ID, false, now); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("more routine tasks keep running without the owner", func(t *testing.T) {
		for i := 2; i <= 3; i++ {
			r, err := run(owner, fmt.Sprintf("routine-run-%04d", i), probeIn("reorder", "", 4000))
			succeeded(t, r, err)
		}
		ranTimes(t, 3)
		t.Logf("owner interactions: 3 routine runs after 1 policy, versus 3 approvals before")
	})

	t.Run("the cumulative budget is a hard stop", func(t *testing.T) {
		r, err := run(owner, "routine-run-0004", probeIn("reorder", "", 4000))
		needsOwner(t, r, err, repository.DelegationReasonBudget)
		ranTimes(t, 3)
	})

	t.Run("a retried key neither spends nor runs again", func(t *testing.T) {
		r, err := run(owner, "routine-run-0001", probeIn("reorder", "", 4000))
		if err != nil || !r.Replayed || r.Status != StatusSucceeded {
			t.Fatalf("replay = %+v, %v", r, err)
		}
		ranTimes(t, 3)
		if _, err := run(owner, "routine-run-0001", probeIn("reorder", "", 4001)); err == nil {
			t.Fatal("a key reused for a different amount was accepted")
		}
		ranTimes(t, 3)
	})

	t.Run("out of policy goes to the owner, not to the tool", func(t *testing.T) {
		over, err := run(owner, "routine-big-0001", probeIn("reorder", "", 6000)) // limit is 5000
		needsOwner(t, over, err, repository.DelegationReasonOverLimit)
		for key, c := range map[string]struct {
			kind   string
			reason string
		}{
			"routine-hi-0001":  {"payroll_release", repository.DelegationReasonHighAuthority},
			"routine-hi-0002":  {"reorder.payroll", repository.DelegationReasonHighAuthority},
			"routine-hi-0003":  {"legal_commitment", repository.DelegationReasonHighAuthority},
			"routine-hi-0004":  {"policy_change", repository.DelegationReasonHighAuthority},
			"routine-nodel-01": {"wire_transfer", repository.DelegationReasonNotDelegable},
		} {
			r, err := run(owner, key, probeIn(c.kind, "", 0))
			needsOwner(t, r, err, c.reason)
		}
		ranTimes(t, 3)
	})

	t.Run("a member cannot spend the owner's authority", func(t *testing.T) {
		r, err := run(f.a.asMember(), "routine-member-0001", probeIn("reorder", "", 100))
		needsOwner(t, r, err, repository.DelegationReasonPreflightError)
		ranTimes(t, 3)
	})

	t.Run("cross-tenant requests are denied", func(t *testing.T) {
		// Another business's owner gets nothing from A's policy.
		r, err := run(f.b.asOwner(), "routine-b-0001", probeIn("reorder", "", 100))
		needsOwner(t, r, err, repository.DelegationReasonNoPolicy)
		// Naming A's business with B's user is refused before the ledger
		// or the tool is reached.
		evil := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
		if _, err := run(evil, "routine-evil-0001", probeIn("reorder", "", 100)); !errors.Is(err, ErrDenied) {
			t.Fatalf("err = %v, want ErrDenied", err)
		}
		if n := f.count(t, `SELECT count(*) FROM delegation_decisions WHERE request_key = 'routine-evil-0001'`); n != 0 {
			t.Fatalf("%d decisions recorded for a cross-tenant request", n)
		}
		// B's own spend is separate from A's.
		if n := f.count(t, `SELECT coalesce(sum(spent_cents), 0)::bigint FROM delegation_spend WHERE workspace_id = $1`, f.b.ws); n != 0 {
			t.Fatalf("business B has %d cents of delegated spend", n)
		}
		ranTimes(t, 3)
	})

	t.Run("budget holds under concurrent use", func(t *testing.T) {
		if _, err := ledger.CreatePolicy(ctx, f.a.ws, f.a.owner.ID, repository.DelegationPolicyInput{
			Kind: "supplier_payment", PerActionLimit: 5000, Budget: 10000,
			Period: domain.DelegationMonthly, ExpiresAt: now.Add(24 * time.Hour)}, now); err != nil {
			t.Fatal(err)
		}
		const tries = 8
		results := make([]Result, tries)
		errs := make([]error, tries)
		var wg sync.WaitGroup
		for i := range results {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i], errs[i] = run(owner, fmt.Sprintf("routine-pay-%04d", i), probeIn("supplier_payment", "", 4000))
			}()
		}
		wg.Wait()
		ok := 0
		for i, r := range results {
			if errs[i] != nil {
				t.Fatalf("request %d: %v", i, errs[i])
			}
			if r.Status == StatusSucceeded {
				ok++
			}
		}
		if ok != 2 { // 2 x 4000 fits in 10000, a third does not
			t.Fatalf("%d concurrent payments ran, want exactly 2", ok)
		}
		ranTimes(t, 5)
	})

	t.Run("a revoked policy takes effect at once", func(t *testing.T) {
		if err := ledger.RevokePolicy(ctx, f.a.ws, f.a.member.ID, pol.ID, now); !errors.Is(err, repository.ErrNotOwner) {
			t.Fatalf("member revoked: %v", err)
		}
		if err := ledger.RevokePolicy(ctx, f.a.ws, f.a.owner.ID, pol.ID, now); err != nil {
			t.Fatal(err)
		}
		r, err := run(owner, "routine-after-revoke-1", probeIn("reorder", "", 100))
		needsOwner(t, r, err, repository.DelegationReasonRevoked)
		ranTimes(t, 5)
	})

	t.Run("every decision and run is on the record", func(t *testing.T) {
		if n := f.count(t, `SELECT count(*) FROM delegation_decisions WHERE workspace_id = $1 AND outcome = 'allowed'`, f.a.ws); n != 5 {
			t.Errorf("%d allowed decisions, want 5", n)
		}
		if n := f.count(t, `SELECT count(*) FROM delegation_decisions WHERE workspace_id = $1 AND outcome <> 'allowed'`, f.a.ws); n < 10 {
			t.Errorf("%d blocked decisions recorded, want at least 10", n)
		}
		if n := f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'routine_probe' AND status = 'succeeded' AND verified`, f.a.ws); n != 5 {
			t.Errorf("%d verified executions, want 5", n)
		}
		if n := f.count(t, `SELECT count(*) FROM aum_executions WHERE workspace_id = $1 AND tool = 'routine_probe'`, f.a.ws); n != 5 {
			t.Errorf("%d executions stored, want 5: blocked requests must not leave one", n)
		}
	})
}
