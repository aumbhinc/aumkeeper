package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/money"

	"github.com/jackc/pgx/v5/pgxpool"
)

type delegationFixture struct {
	ctx            context.Context
	pool           *pgxpool.Pool
	store          *Delegations
	a, b           int // workspaces
	ownerA, ownerB int
	memberA        int
	now            time.Time
}

func newDelegationFixture(t *testing.T) *delegationFixture {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	f := &delegationFixture{ctx: ctx, pool: pool, store: NewDelegations(New(pool)),
		now: time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)}
	f.a = newWorkspace(t, ctx, pool, "delegate-a@example.test").ID
	f.b = newWorkspace(t, ctx, pool, "delegate-b@example.test").ID
	for ws, owner := range map[int]*int{f.a: &f.ownerA, f.b: &f.ownerB} {
		if err := pool.QueryRow(ctx, "SELECT user_id FROM workspace_members WHERE workspace_id=$1 AND role='owner'", ws).Scan(owner); err != nil {
			t.Fatal(err)
		}
	}
	m, err := NewAccountRepository(New(pool)).UpsertUser(ctx, "delegate-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	f.memberA = m.ID
	if _, err := pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", f.a, m.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *delegationFixture) policy(t *testing.T, ws, owner int, kind, scope string, per, budget money.Cents) DelegationPolicy {
	t.Helper()
	p, err := f.store.CreatePolicy(f.ctx, ws, owner, DelegationPolicyInput{
		Kind: kind, Scope: scope, PerActionLimit: per, Budget: budget,
		Period: domain.DelegationDaily, ExpiresAt: f.now.Add(24 * time.Hour),
	}, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *delegationFixture) decide(t *testing.T, ws, user int, kind, scope string, amount money.Cents, key string) DelegationDecision {
	t.Helper()
	d, err := f.store.Decide(f.ctx, ws, user, DelegationRequest{Kind: kind, Scope: scope, Amount: amount, RequestKey: key}, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *delegationFixture) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func wantDecision(t *testing.T, d DelegationDecision, outcome, reason string) {
	t.Helper()
	if d.Outcome != outcome || d.Reason != reason {
		t.Fatalf("decision = %s/%s, want %s/%s", d.Outcome, d.Reason, outcome, reason)
	}
}

func TestDelegationDefaultDenyAndBoundaries(t *testing.T) {
	f := newDelegationFixture(t)
	// No policy: escalated, and recorded.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "k0"), domain.DelegationEscalated, DelegationReasonNoPolicy)

	f.policy(t, f.a, f.ownerA, "reorder", "", 2500, 5000) // $25.00 per action, $50.00 a day
	// One cent over the per-action limit escalates and spends nothing.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 2501, "k1"), domain.DelegationEscalated, DelegationReasonOverLimit)
	// Exactly at the limit is allowed, twice, which uses the whole budget.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 2500, "k2"), domain.DelegationAllowed, DelegationReasonPolicy)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 2499, "k3"), domain.DelegationAllowed, DelegationReasonPolicy)
	// $49.99 spent: one more cent fits exactly, then nothing.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 2, "k4"), domain.DelegationEscalated, DelegationReasonBudget)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 1, "k5"), domain.DelegationAllowed, DelegationReasonPolicy)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 1, "k6"), domain.DelegationEscalated, DelegationReasonBudget)
	if n := f.count(t, "SELECT spent_cents FROM delegation_spend WHERE workspace_id=$1", f.a); n != 5000 {
		t.Fatalf("spent %d, want 5000", n)
	}
	// A new day has a fresh budget.
	f.now = f.now.Add(12 * time.Hour)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 2500, "k7"), domain.DelegationAllowed, DelegationReasonPolicy)
	// Negative amounts are denied.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", -1, "k8"), domain.DelegationDenied, DelegationReasonInvalidAmount)
	// Every decision was audited, one row each.
	if n := f.count(t, "SELECT count(*) FROM delegation_decisions WHERE workspace_id=$1", f.a); n != 9 {
		t.Fatalf("audit rows = %d, want 9", n)
	}
	if n := f.count(t, "SELECT count(*) FROM delegation_decisions WHERE workspace_id=$1 AND outcome='allowed'", f.a); n != 4 {
		t.Fatalf("allowed audit rows = %d, want 4", n)
	}
}

func TestDelegationConcurrentBudget(t *testing.T) {
	f := newDelegationFixture(t)
	f.policy(t, f.a, f.ownerA, "reorder", "", 1000, 1000) // $10.00 a day
	// Pre-spend $9.70 so the race is over the last 30 cents.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 970, "pre"), domain.DelegationAllowed, DelegationReasonPolicy)
	const racers = 12
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan DelegationDecision, racers)
	for i := range racers {
		wg.Go(func() {
			<-start
			d, err := f.store.Decide(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", Amount: 7, RequestKey: fmt.Sprintf("race-%d", i)}, f.now)
			if err != nil {
				t.Error(err)
				return
			}
			results <- d
		})
	}
	close(start)
	wg.Wait()
	close(results)
	allowed := 0
	for d := range results {
		if d.Allowed() {
			allowed++
		} else if d.Reason != DelegationReasonBudget {
			t.Fatalf("unexpected decision %s/%s", d.Outcome, d.Reason)
		}
	}
	// 30 cents left, 7 cents each: exactly four fit.
	if allowed != 4 {
		t.Fatalf("allowed %d racers, want 4", allowed)
	}
	if n := f.count(t, "SELECT spent_cents FROM delegation_spend WHERE workspace_id=$1", f.a); n != 998 {
		t.Fatalf("spent %d, want 998", n)
	}
	// Racing for the last two cents in exact amounts: only one wins and the
	// budget is spent exactly.
	results = make(chan DelegationDecision, racers)
	start = make(chan struct{})
	for i := range racers {
		wg.Go(func() {
			<-start
			d, err := f.store.Decide(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", Amount: 2, RequestKey: fmt.Sprintf("last-%d", i)}, f.now)
			if err != nil {
				t.Error(err)
				return
			}
			results <- d
		})
	}
	close(start)
	wg.Wait()
	close(results)
	allowed = 0
	for d := range results {
		if d.Allowed() {
			allowed++
		}
	}
	if allowed != 1 {
		t.Fatalf("allowed %d for the last two cents, want 1", allowed)
	}
	if n := f.count(t, "SELECT spent_cents FROM delegation_spend WHERE workspace_id=$1", f.a); n != 1000 {
		t.Fatalf("spent %d, want exactly the 1000 budget", n)
	}
}

func TestDelegationReplay(t *testing.T) {
	f := newDelegationFixture(t)
	f.policy(t, f.a, f.ownerA, "reorder", "", 600, 1000)
	first := f.decide(t, f.a, f.ownerA, "reorder", "", 600, "same")
	wantDecision(t, first, domain.DelegationAllowed, DelegationReasonPolicy)
	// Sequential and concurrent replays return the same decision and spend
	// nothing more, though a second $6 would have gone over budget.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			d, err := f.store.Decide(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", Amount: 600, RequestKey: "same"}, f.now)
			if err != nil {
				t.Error(err)
				return
			}
			// A replay never authorises another execution.
			if !d.Replayed || d.ID != first.ID || d.Allowed() || !d.AlreadyAllowed() {
				t.Errorf("replay = %+v", d)
			}
		})
	}
	wg.Wait()
	if n := f.count(t, "SELECT spent_cents FROM delegation_spend WHERE workspace_id=$1", f.a); n != 600 {
		t.Fatalf("spent %d after replays, want 600", n)
	}
	if n := f.count(t, "SELECT count(*) FROM delegation_decisions WHERE workspace_id=$1", f.a); n != 1 {
		t.Fatalf("decision rows %d, want 1", n)
	}
	if n := f.count(t, "SELECT replays FROM delegation_decisions WHERE workspace_id=$1", f.a); n != 8 {
		t.Fatalf("replays counted %d, want 8", n)
	}
	// The same key with a different amount is refused, not re-decided.
	if _, err := f.store.Decide(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", Amount: 1, RequestKey: "same"}, f.now); !errors.Is(err, ErrDelegationKeyReused) {
		t.Fatalf("reused key: %v", err)
	}
	// A brand-new key racing itself is decided once.
	results := make(chan DelegationDecision, 6)
	for range 6 {
		wg.Go(func() {
			d, err := f.store.Decide(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", Amount: 400, RequestKey: "fresh"}, f.now)
			if err != nil {
				t.Error(err)
				return
			}
			results <- d
		})
	}
	wg.Wait()
	close(results)
	ids := map[int64]bool{}
	runs := 0
	for d := range results {
		ids[d.ID] = true
		if d.Allowed() {
			runs++
		} else if !d.AlreadyAllowed() {
			t.Fatalf("fresh key decision %s/%s", d.Outcome, d.Reason)
		}
	}
	if len(ids) != 1 || runs != 1 {
		t.Fatalf("fresh key produced %d decisions authorising %d runs", len(ids), runs)
	}
	if n := f.count(t, "SELECT spent_cents FROM delegation_spend WHERE workspace_id=$1", f.a); n != 1000 {
		t.Fatalf("spent %d, want 1000", n)
	}
}

func TestDelegationExpiryRevocationPause(t *testing.T) {
	f := newDelegationFixture(t)
	p := f.policy(t, f.a, f.ownerA, "reorder", "", 500, 5000)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "e1"), domain.DelegationAllowed, DelegationReasonPolicy)

	// Paused: everything escalates, and resuming restores it.
	if err := f.store.SetPaused(f.ctx, f.a, f.ownerA, true, f.now); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "p1"), domain.DelegationEscalated, DelegationReasonPaused)
	if paused, _ := f.store.Paused(f.ctx, f.b); paused {
		t.Fatal("pause leaked to another workspace")
	}
	if err := f.store.SetPaused(f.ctx, f.a, f.memberA, false, f.now); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("member resumed delegation: %v", err)
	}
	if err := f.store.SetPaused(f.ctx, f.a, f.ownerA, false, f.now); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "p2"), domain.DelegationAllowed, DelegationReasonPolicy)

	// Expired: at the exact expiry instant it no longer applies.
	at := f.now
	f.now = p.ExpiresAt
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "x1"), domain.DelegationEscalated, DelegationReasonExpired)
	f.now = p.ExpiresAt.Add(-time.Nanosecond)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "x2"), domain.DelegationAllowed, DelegationReasonPolicy)
	f.now = at

	// Revoked: by a member is refused, by the owner takes effect at once.
	if err := f.store.RevokePolicy(f.ctx, f.a, f.memberA, p.ID, f.now); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("member revoked: %v", err)
	}
	if err := f.store.RevokePolicy(f.ctx, f.b, f.ownerB, p.ID, f.now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other tenant revoked: %v", err)
	}
	if err := f.store.RevokePolicy(f.ctx, f.a, f.ownerA, p.ID, f.now); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "r1"), domain.DelegationEscalated, DelegationReasonRevoked)

	// Replacing a policy keeps the period's spending (no budget reset).
	// $2.00 was spent today (e1, p2; x2 fell in the next day).
	f.policy(t, f.a, f.ownerA, "reorder", "", 200, 200)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "n1"), domain.DelegationEscalated, DelegationReasonBudget)
}

func TestDelegationScopeAndOwnerOnly(t *testing.T) {
	f := newDelegationFixture(t)
	// Only an owner can create; a member cannot, nor an owner of another
	// workspace.
	in := DelegationPolicyInput{Kind: "reorder", PerActionLimit: 100, Budget: 100, Period: domain.DelegationDaily, ExpiresAt: f.now.Add(time.Hour)}
	if _, err := f.store.CreatePolicy(f.ctx, f.a, f.memberA, in, f.now); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("member created policy: %v", err)
	}
	if _, err := f.store.CreatePolicy(f.ctx, f.a, f.ownerB, in, f.now); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("foreign owner created policy: %v", err)
	}
	// High-authority kinds can never be delegated, through code or SQL.
	for _, k := range append(append([]string{}, domain.HighAuthorityKinds...),
		"payroll_release.weekly", "payroll_releases", "major_spend2", "payroll_release_x", "supplier.legal_terms", "employee_fire") {
		in.Kind = k
		if _, err := f.store.CreatePolicy(f.ctx, f.a, f.ownerA, in, f.now); !errors.Is(err, ErrHighAuthority) {
			t.Fatalf("%s: %v", k, err)
		}
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO delegation_policies (workspace_id, action_kind, per_action_limit_cents, budget_cents, budget_period, expires_at)
			VALUES ($1, $2, 0, 0, 'day', NOW() + interval '1 day')`, f.a, k); err == nil {
			t.Fatalf("database stored a policy for %s", k)
		}
		wantDecision(t, f.decide(t, f.a, f.ownerA, k, "", 0, "ha-"+k), domain.DelegationEscalated, DelegationReasonHighAuthority)
	}
	// Only the closed list of routine kinds is delegable: synonyms and
	// anything unlisted are refused in code and SQL and escalate.
	for _, k := range []string{"majorspend", "major__spend", "pay_roll", "hire_staff", "wage_change",
		"salary_release", "sign_contract", "lease_sign", "refund", "reorders", "reorder_x"} {
		in.Kind = k
		if _, err := f.store.CreatePolicy(f.ctx, f.a, f.ownerA, in, f.now); !errors.Is(err, ErrNotDelegable) {
			t.Fatalf("%s: %v", k, err)
		}
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO delegation_policies (workspace_id, action_kind, per_action_limit_cents, budget_cents, budget_period, expires_at)
			VALUES ($1, $2, 0, 0, 'day', NOW() + interval '1 day')`, f.a, k); err == nil {
			t.Fatalf("database stored a policy for %s", k)
		}
		wantDecision(t, f.decide(t, f.a, f.ownerA, k, "", 0, "nd-"+k), domain.DelegationEscalated, DelegationReasonNotDelegable)
	}
	// Invalid policies.
	for _, bad := range []DelegationPolicyInput{
		{Kind: "reorder", PerActionLimit: 200, Budget: 100, Period: "day", ExpiresAt: f.now.Add(time.Hour)},
		{Kind: "reorder", PerActionLimit: -1, Budget: 100, Period: "day", ExpiresAt: f.now.Add(time.Hour)},
		{Kind: "reorder", PerActionLimit: 1, Budget: 100, Period: "year", ExpiresAt: f.now.Add(time.Hour)},
		{Kind: "reorder", PerActionLimit: 1, Budget: 100, Period: "day", ExpiresAt: f.now},
		{Kind: "reorder", PerActionLimit: 1, Budget: 100, Period: "day", ExpiresAt: f.now.Add(MaxDelegationLifetime + time.Hour)},
		{Kind: "Reorder!", PerActionLimit: 1, Budget: 100, Period: "day", ExpiresAt: f.now.Add(time.Hour)},
	} {
		if _, err := f.store.CreatePolicy(f.ctx, f.a, f.ownerA, bad, f.now); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	// An exact scope wins over the wildcard; other scopes use the wildcard.
	f.policy(t, f.a, f.ownerA, "reorder", "", 100, 1000)
	exact := f.policy(t, f.a, f.ownerA, "reorder", "supplier:7", 500, 1000)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:7", 500, "s1"), domain.DelegationAllowed, DelegationReasonPolicy)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:8", 500, "s2"), domain.DelegationEscalated, DelegationReasonOverLimit)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:8", 100, "s3"), domain.DelegationAllowed, DelegationReasonPolicy)
	// Revoking the exact-scope policy does not fall back to the wildcard
	// for that scope; other scopes keep the wildcard.
	if err := f.store.RevokePolicy(f.ctx, f.a, f.ownerA, exact.ID, f.now); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:7", 1, "s5"), domain.DelegationEscalated, DelegationReasonRevoked)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:9", 1, "s6"), domain.DelegationAllowed, DelegationReasonPolicy)
	// Nor does an expired exact-scope policy.
	f.policy(t, f.a, f.ownerA, "reorder", "supplier:7", 500, 1000)
	f.now = f.now.Add(25 * time.Hour)
	f.policy(t, f.a, f.ownerA, "reorder", "", 100, 1000) // a live wildcard
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:7", 1, "s7"), domain.DelegationEscalated, DelegationReasonExpired)
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "supplier:9", 1, "s8"), domain.DelegationAllowed, DelegationReasonPolicy)
	// A scoped policy never covers a different kind.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "supplier_payment", "supplier:7", 1, "s4"), domain.DelegationEscalated, DelegationReasonNoPolicy)
}

func TestDelegationTenantIsolation(t *testing.T) {
	f := newDelegationFixture(t)
	f.policy(t, f.b, f.ownerB, "reorder", "", 5000, 50000)
	// B's policy never authorises A.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "t1"), domain.DelegationEscalated, DelegationReasonNoPolicy)
	// B's owner acting against A's workspace is not a member there.
	f.policy(t, f.a, f.ownerA, "reorder", "", 100, 100)
	wantDecision(t, f.decide(t, f.a, f.ownerB, "reorder", "", 100, "t2"), domain.DelegationDenied, DelegationReasonNotMember)
	// Request keys are per workspace: the same key in B is a new decision.
	wantDecision(t, f.decide(t, f.b, f.ownerB, "reorder", "", 100, "t1"), domain.DelegationAllowed, DelegationReasonPolicy)
	// A's budget was not touched by anything above.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "reorder", "", 100, "t3"), domain.DelegationAllowed, DelegationReasonPolicy)
	// A plain member never has actions run on their behalf.
	wantDecision(t, f.decide(t, f.a, f.memberA, "reorder", "", 0, "t4"), domain.DelegationDenied, DelegationReasonRole)
	// Owners see only their own policies and decisions.
	if ps, err := f.store.Policies(f.ctx, f.a, f.ownerB); err != nil || len(ps) != 0 {
		t.Fatalf("foreign owner listed policies: %v %v", ps, err)
	}
	if ds, err := f.store.Decisions(f.ctx, f.a, f.ownerB, 10); err != nil || len(ds) != 0 {
		t.Fatalf("foreign owner listed decisions: %v %v", ds, err)
	}
	if ds, err := f.store.Decisions(f.ctx, f.a, f.memberA, 10); err != nil || len(ds) != 0 {
		t.Fatalf("member listed decisions: %v %v", ds, err)
	}
	ds, err := f.store.Decisions(f.ctx, f.a, f.ownerA, 10)
	if err != nil || len(ds) != 4 {
		t.Fatalf("own decisions: %d %v", len(ds), err)
	}
	for _, d := range ds {
		if d.WorkspaceID != f.a {
			t.Fatalf("decision from workspace %d listed for %d", d.WorkspaceID, f.a)
		}
	}
	// Record never allows.
	if _, err := f.store.Record(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", RequestKey: "rec"}, domain.DelegationAllowed, "x"); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("Record allowed: %v", err)
	}
}

func TestDelegationPeriodStart(t *testing.T) {
	// Sunday 2026-12-13 23:30 in Phoenix is Monday 06:30 UTC.
	now := time.Date(2026, 12, 14, 6, 30, 0, 0, time.UTC)
	for _, tc := range []struct{ tz, period, want string }{
		{"", "day", "2026-12-14"},
		{"America/Phoenix", "day", "2026-12-13"},
		{"America/Phoenix", "week", "2026-12-07"},
		{"", "week", "2026-12-14"},
		{"America/Phoenix", "month", "2026-12-01"},
		{"Not/AZone", "day", "2026-12-14"},
	} {
		if got := delegationPeriodStart(now, tc.tz, tc.period).Format("2006-01-02"); got != tc.want {
			t.Errorf("%s %s: %s, want %s", tc.tz, tc.period, got, tc.want)
		}
	}
}

// Review of #711: a replayed key must never authorise a new execution,
// whoever presents it and whatever changed since.
func TestDelegationReplayNeverAuthorises(t *testing.T) {
	f := newDelegationFixture(t)
	p := f.policy(t, f.a, f.ownerA, "reorder", "", 500, 5000)
	if _, err := f.pool.Exec(f.ctx, "UPDATE workspace_members SET role='admin' WHERE workspace_id=$1 AND user_id=$2", f.a, f.memberA); err != nil {
		t.Fatal(err)
	}
	if d := f.decide(t, f.a, f.memberA, "reorder", "", 100, "K"); !d.Allowed() {
		t.Fatalf("first decision %s/%s", d.Outcome, d.Reason)
	}
	// Another actor presenting the same key is refused outright.
	if _, err := f.store.Decide(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "reorder", Amount: 100, RequestKey: "K"}, f.now); !errors.Is(err, ErrDelegationKeyReused) {
		t.Fatalf("other actor replay: %v", err)
	}
	replay := func(step string) {
		t.Helper()
		d := f.decide(t, f.a, f.memberA, "reorder", "", 100, "K")
		if d.Allowed() || !d.AlreadyAllowed() || !d.Replayed {
			t.Fatalf("replay %s: allowed=%v already=%v", step, d.Allowed(), d.AlreadyAllowed())
		}
	}
	replay("plain")
	if err := f.store.SetPaused(f.ctx, f.a, f.ownerA, true, f.now); err != nil {
		t.Fatal(err)
	}
	replay("after pause")
	if err := f.store.SetPaused(f.ctx, f.a, f.ownerA, false, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokePolicy(f.ctx, f.a, f.ownerA, p.ID, f.now); err != nil {
		t.Fatal(err)
	}
	replay("after revoke")
	if _, err := f.pool.Exec(f.ctx, "DELETE FROM workspace_members WHERE workspace_id=$1 AND user_id=$2", f.a, f.memberA); err != nil {
		t.Fatal(err)
	}
	replay("after removal")
	// Record can never hand back an allowance: a failed preflight under an
	// allowed key is an error, not the stored allowance.
	if d, err := f.store.Record(f.ctx, f.a, f.memberA, DelegationRequest{Kind: "reorder", Amount: 100, RequestKey: "K"},
		domain.DelegationDenied, DelegationReasonPreflightError); !errors.Is(err, ErrDelegationKeyReused) || d.Allowed() || d.Outcome != "" {
		t.Fatalf("Record on allowed key: %+v %v", d, err)
	}
	// An escalated key stays escalated after the owner allows the kind.
	wantDecision(t, f.decide(t, f.a, f.ownerA, "customer_reminder", "", 100, "E"), domain.DelegationEscalated, DelegationReasonNoPolicy)
	f.policy(t, f.a, f.ownerA, "customer_reminder", "", 500, 5000)
	if d := f.decide(t, f.a, f.ownerA, "customer_reminder", "", 100, "E"); d.Allowed() || d.Outcome != domain.DelegationEscalated || !d.Replayed {
		t.Fatalf("escalated key re-decided: %+v", d)
	}
	wantDecision(t, f.decide(t, f.a, f.ownerA, "customer_reminder", "", 100, "E2"), domain.DelegationAllowed, DelegationReasonPolicy)
}

func TestDelegationRecordChecksMembership(t *testing.T) {
	f := newDelegationFixture(t)
	// B's owner asking for a high-authority action in A is audited as a
	// denial for a non-member, not as an escalation to A's owner.
	d, err := f.store.Record(f.ctx, f.a, f.ownerB, DelegationRequest{Kind: "payroll_release", RequestKey: "hb"},
		domain.DelegationEscalated, DelegationReasonHighAuthority)
	if err != nil {
		t.Fatal(err)
	}
	wantDecision(t, d, domain.DelegationDenied, DelegationReasonNotMember)
	d, err = f.store.Record(f.ctx, f.a, f.ownerA, DelegationRequest{Kind: "payroll_release", RequestKey: "ha"},
		domain.DelegationEscalated, DelegationReasonHighAuthority)
	if err != nil {
		t.Fatal(err)
	}
	wantDecision(t, d, domain.DelegationEscalated, DelegationReasonHighAuthority)
}

// Review of #711 (M1): the stored role decides, not the session. An owner
// demoted in the database, or a plain member, is never allowed by Decide.
func TestDelegationDecideChecksStoredRole(t *testing.T) {
	f := newDelegationFixture(t)
	f.policy(t, f.a, f.ownerA, "reorder", "", 500, 5000)
	wantDecision(t, f.decide(t, f.a, f.memberA, "reorder", "", 100, "m1"), domain.DelegationDenied, DelegationReasonRole)
	if _, err := f.pool.Exec(f.ctx, "UPDATE workspace_members SET role='admin' WHERE workspace_id=$1 AND user_id=$2", f.a, f.memberA); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.decide(t, f.a, f.memberA, "reorder", "", 100, "m2"), domain.DelegationAllowed, DelegationReasonPolicy)
	if _, err := f.pool.Exec(f.ctx, "UPDATE workspace_members SET role='member' WHERE workspace_id=$1 AND user_id=$2", f.a, f.memberA); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.decide(t, f.a, f.memberA, "reorder", "", 100, "m3"), domain.DelegationDenied, DelegationReasonRole)
	// Missing actors are refused before anything is stored.
	if _, err := f.store.Decide(f.ctx, f.a, 0, DelegationRequest{Kind: "reorder", RequestKey: "z"}, f.now); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("user 0 decide: %v", err)
	}
	if _, err := f.store.Record(f.ctx, f.a, 0, DelegationRequest{Kind: "reorder", RequestKey: "z"}, domain.DelegationDenied, "x"); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("user 0 record: %v", err)
	}
}
