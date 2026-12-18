package aum

// Objectives on Postgres through the real executor and the real sale tools
// (#641): a complete multi-step objective, interruption and resumption,
// no repeated side effects, retries, the bound on parallel work, and who may
// see or change an objective. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// allPlans is a plan check under which every business has Aum.
type allPlans struct{}

func (allPlans) AllowsAum(context.Context, int) (bool, error) { return true, nil }

func (f *fixture) engine(t *testing.T, store ObjectiveStore, extra ...Tool) *Engine {
	t.Helper()
	ex := f.executor(t, extra...)
	if store == nil {
		store = NewPGObjectives(f.pool)
	}
	return &Engine{Runner: ex, Tools: ex.Tools, Store: store, Roles: f.store, Plans: allPlans{}, Backoff: 5 * time.Millisecond}
}

// createOnly stores a plan without starting it, so a test decides who
// drives it and when.
func createOnly(t *testing.T, eng *Engine, actor Actor, key string, p Plan) Objective {
	t.Helper()
	p, err := p.Normalize(eng.Tools)
	if err != nil {
		t.Fatal(err)
	}
	o, _, _, err := eng.Store.Create(context.Background(), actor.WorkspaceID, actor.UserID, key, p, p.Hash(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func taskByRef(tasks []Task, ref string) Task {
	for _, t := range tasks {
		if t.Ref == ref {
			return t
		}
	}
	return Task{}
}

func (f *fixture) status(t *testing.T, eng *Engine, actor Actor, id int64) (Objective, []Task) {
	t.Helper()
	o, tasks, err := eng.Status(context.Background(), actor, id)
	if err != nil {
		t.Fatal(err)
	}
	return o, tasks
}

// sideEffect is a tool that counts how often it really ran, and how many
// ran at once.
type sideEffect struct {
	runs, live, peak atomic.Int32
	delay            time.Duration
	// started gets a signal when a run begins; block, if set, holds the run
	// until it is closed or the run's context ends.
	started chan struct{}
	block   chan struct{}
}

func (s *sideEffect) tool(name string, tier string, rerunnable bool) Tool {
	t := Tool{
		Name: name, Tier: tier, Rerunnable: rerunnable,
		Authorize: func(_ context.Context, a Actor) error {
			if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
				return nil
			}
			return ErrDenied
		},
		Run: func(ctx context.Context, _ Actor, _ json.RawMessage) (json.RawMessage, error) {
			n := s.runs.Add(1)
			l := s.live.Add(1)
			defer s.live.Add(-1)
			for {
				p := s.peak.Load()
				if l <= p || s.peak.CompareAndSwap(p, l) {
					break
				}
			}
			if s.started != nil {
				select {
				case s.started <- struct{}{}:
				default:
				}
			}
			if s.block != nil {
				select {
				case <-s.block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if s.delay > 0 {
				time.Sleep(s.delay)
			}
			return json.Marshal(map[string]int32{"run": n})
		},
	}
	if tier == TierDraft {
		t.Verify = func(context.Context, Actor, json.RawMessage) error { return nil }
	}
	return t
}

// One complete multi-step business objective, end to end: two sale drafts
// prepared side by side, one checked using the other's result, a person's
// approval, and a last check. Nothing is sold or taken from stock, because a
// person confirms sales on the review page, not the engine.
func TestObjectiveCompletesAMultiStepBusinessObjective(t *testing.T) {
	f := newFixture(t, "aum_objective_demo")
	ctx := context.Background()
	eng := f.engine(t, nil)
	tea := f.a.tea.ID
	fromDraft := func(ref string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"draft_id":{"from":%q,"path":"draft.id"}}`, ref))
	}
	plan := Plan{Title: "Prepare two counter sales for approval", MaxParallel: 2, Steps: []Step{
		{Ref: "sale_a", Tool: ToolRecordSale, Input: saleInput(tea, 2)},
		{Ref: "sale_b", Tool: ToolRecordSale, Input: saleInput(tea, 1)},
		{Ref: "check_a", Tool: ToolSaleDraftStatus, After: []string{"sale_a"}, Input: fromDraft("sale_a")},
		{Ref: "approve", Approval: true, After: []string{"check_a", "sale_b"}},
		{Ref: "check_b", Tool: ToolSaleDraftStatus, After: []string{"approve", "sale_b"}, Input: fromDraft("sale_b")},
	}}
	member := f.a.asMember()
	obj, _, created, err := eng.Submit(ctx, member, "objective-demo-01", plan)
	if err != nil || !created {
		t.Fatalf("submit: %v created=%v", err, created)
	}
	eng.Wait()

	// It works as far as it can and waits for the person.
	o, tasks := f.status(t, eng, member, obj.ID)
	if o.Status != ObjectiveRunning {
		t.Fatalf("objective is %s while waiting for approval", o.Status)
	}
	for ref, want := range map[string]string{"sale_a": TaskSucceeded, "sale_b": TaskSucceeded, "check_a": TaskSucceeded,
		"approve": TaskAwaitingApproval, "check_b": TaskPending} {
		if got := taskByRef(tasks, ref).Status; got != want {
			t.Errorf("%s is %s, want %s", ref, got, want)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, f.a.ws); n != 2 {
		t.Errorf("%d drafts, want 2", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key LIKE $2`,
		f.a.ws, fmt.Sprintf("aumobj-%d-%%", obj.ID)); n != 3 {
		t.Errorf("%d executions before approval, want 3", n)
	}

	// Approval by the owner carries it to the end.
	if _, err := eng.Decide(ctx, f.a.asOwner(), obj.ID, "approve", true); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks = f.status(t, eng, member, obj.ID)
	if o.Status != ObjectiveSucceeded || o.FinishedAt == nil || o.Interventions != 1 {
		t.Fatalf("objective = %+v", o)
	}
	var a, checkA, b, checkB SaleDraftOutput
	for ref, dst := range map[string]*SaleDraftOutput{"sale_a": &a, "check_a": &checkA, "sale_b": &b, "check_b": &checkB} {
		tk := taskByRef(tasks, ref)
		if tk.Status != TaskSucceeded || !tk.Verified {
			t.Errorf("%s = %s verified=%v", ref, tk.Status, tk.Verified)
		}
		if err := json.Unmarshal(tk.Output, dst); err != nil {
			t.Fatalf("%s output %s: %v", ref, tk.Output, err)
		}
	}
	// The results are the real drafts, and each check read the draft the
	// earlier step made.
	if a.Draft.ID == 0 || b.Draft.ID == 0 || a.Draft.ID == b.Draft.ID ||
		checkA.Draft.ID != a.Draft.ID || checkB.Draft.ID != b.Draft.ID {
		t.Errorf("drafts: a=%d checkA=%d b=%d checkB=%d", a.Draft.ID, checkA.Draft.ID, b.Draft.ID, checkB.Draft.ID)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1 AND status = 'pending'`, f.a.ws); n != 2 {
		t.Errorf("%d pending drafts, want 2", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws); n != 0 {
		t.Errorf("%d orders recorded by the engine", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, tea); n != 10 {
		t.Errorf("stock = %d, want 10", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key LIKE $2 AND status = 'succeeded' AND verified`,
		f.a.ws, fmt.Sprintf("aumobj-%d-%%", obj.ID)); n != 4 {
		t.Errorf("%d verified executions, want 4", n)
	}

	// The audit trail tells the story in order.
	trail, err := eng.Trail(ctx, member, obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range trail {
		kinds = append(kinds, e.Event)
	}
	last := -1
	for _, want := range []string{"created", "dispatched", "succeeded", "awaiting_approval", "approved", "dispatched", "succeeded", "objective_succeeded"} {
		i := slices.Index(kinds[last+1:], want)
		if i < 0 {
			t.Fatalf("trail %v lacks %q after position %d", kinds, want, last)
		}
		last += i + 1
	}
	for _, e := range trail {
		if e.Event == "approved" && e.ActorID != f.a.owner.ID {
			t.Errorf("approval attributed to user %d, want the owner", e.ActorID)
		}
	}

	// Submitting the same objective again changes nothing.
	again, _, created, err := eng.Submit(ctx, member, "objective-demo-01", plan)
	eng.Wait()
	if err != nil || created || again.ID != obj.ID {
		t.Fatalf("second submit: %v created=%v", err, created)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1`, f.a.ws); n != 2 {
		t.Errorf("%d drafts after a repeated submit, want 2", n)
	}

	// What the objective cost the business: one completed, one person step.
	st, err := eng.Summary(ctx, f.a.asOwner())
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 1 || st.Succeeded != 1 || st.Interventions != 1 || st.InterventionsPerCompleted != 1 || st.AvgSeconds < 0 {
		t.Errorf("summary = %+v", st)
	}
}

// A run cut off after its tool ran but before its result was stored is
// picked up after the lease ends. The executor already holds the result, so
// the side effect is not repeated.
func TestObjectiveResumesAfterCrashWithoutRepeatingSideEffects(t *testing.T) {
	f := newFixture(t, "aum_objective_crash")
	ctx := context.Background()
	ship, tell := &sideEffect{}, &sideEffect{}
	lossy := &lossyObjectives{PGObjectives: NewPGObjectives(f.pool)}
	lossy.drop.Store(1)
	eng := f.engine(t, lossy, ship.tool("ship", TierDraft, false), tell.tool("tell", TierRead, true))
	actor := f.a.asMember()

	obj, _, _, err := eng.Submit(ctx, actor, "objective-crash-01", Plan{Title: "Ship it", Steps: []Step{
		{Ref: "ship", Tool: "ship"}, {Ref: "tell", Tool: "tell", After: []string{"ship"}}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks := f.status(t, eng, actor, obj.ID)
	if o.Status != ObjectiveRunning || taskByRef(tasks, "ship").Status != TaskRunning || ship.runs.Load() != 1 {
		t.Fatalf("after the lost outcome: objective %s, ship %s, ran %d", o.Status, taskByRef(tasks, "ship").Status, ship.runs.Load())
	}
	// Before the lease ends nobody takes it over.
	if n, err := eng.ResumeOpen(ctx); err != nil || n != 0 {
		t.Fatalf("ResumeOpen before the lease ended = %d, %v", n, err)
	}

	// The lease ends: a restarted worker finds the objective by itself.
	if _, err := f.pool.Exec(ctx, `UPDATE aum_objective_tasks SET lease_until = NOW() - interval '1 minute'
		WHERE objective_id = $1 AND status = 'running'`, obj.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := eng.ResumeOpen(ctx); err != nil || n != 1 {
		t.Fatalf("ResumeOpen = %d, %v", n, err)
	}
	o, tasks = f.status(t, eng, actor, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s after resuming; task ship %+v", o.Status, taskByRef(tasks, "ship"))
	}
	if ship.runs.Load() != 1 || tell.runs.Load() != 1 {
		t.Errorf("ship ran %d times, tell %d; each must run once", ship.runs.Load(), tell.runs.Load())
	}
	if !strings.Contains(f.events(t, f.a.ws, executionID(t, f, "aumobj-%d-ship", obj.ID)), "replayed") {
		t.Errorf("the executor did not answer the second dispatch from its record")
	}
	trail, _ := eng.Trail(ctx, actor, obj.ID)
	var recovered bool
	for _, e := range trail {
		recovered = recovered || (e.Event == "recovered" && e.TaskRef == "ship")
	}
	if !recovered {
		t.Errorf("the trail does not show the recovery: %+v", trail)
	}
	// Nothing left to do: a second sweep touches nothing.
	if n, err := eng.ResumeOpen(ctx); err != nil || n != 0 {
		t.Errorf("ResumeOpen on a finished objective = %d, %v", n, err)
	}
}

func executionID(t *testing.T, f *fixture, format string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := f.pool.QueryRow(context.Background(), `SELECT id FROM aum_executions WHERE idempotency_key = $1`,
		fmt.Sprintf(format, args...)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// lossyObjectives loses the first n outcomes, as when a process dies
// between a tool finishing and its result being stored.
type lossyObjectives struct {
	*PGObjectives
	drop atomic.Int32
}

func (l *lossyObjectives) Complete(ctx context.Context, ws int, id int64, attempt int, o Outcome, now time.Time) error {
	if l.drop.Add(-1) >= 0 {
		return nil
	}
	return l.PGObjectives.Complete(ctx, ws, id, attempt, o, now)
}

// A step that is not safe to run twice and was cut off midway is not run
// again; the objective stops there and says so, and what comes after it is
// never run.
func TestObjectiveNeverRerunsAnUnsafeStepThatWasInterrupted(t *testing.T) {
	f := newFixture(t, "aum_objective_interrupt")
	ctx := context.Background()
	hold := &sideEffect{started: make(chan struct{}, 1), block: make(chan struct{})}
	after := &sideEffect{}
	eng := f.engine(t, nil, hold.tool("hold", TierDraft, false), after.tool("after", TierRead, true))
	actor := f.a.asMember()
	obj := createOnly(t, eng, actor, "objective-stop-01", Plan{Title: "Stop", Steps: []Step{
		{Ref: "hold", Tool: "hold"}, {Ref: "after", Tool: "after", After: []string{"hold"}}}})

	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.Drive(run, f.a.ws, obj.ID) }()
	select {
	case <-hold.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the step never started")
	}
	stop() // the process is stopped while the step runs
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Drive returned %v", err)
	}
	_, tasks := f.status(t, eng, actor, obj.ID)
	if got := taskByRef(tasks, "hold").Status; got != TaskRunning {
		t.Fatalf("the interrupted step is %s, want running until its lease ends", got)
	}

	if _, err := f.pool.Exec(ctx, `UPDATE aum_objective_tasks SET lease_until = NOW() - interval '1 minute'
		WHERE objective_id = $1 AND status = 'running'`, obj.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := eng.ResumeOpen(ctx); err != nil || n != 1 {
		t.Fatalf("ResumeOpen = %d, %v", n, err)
	}
	o, tasks := f.status(t, eng, actor, obj.ID)
	if o.Status != ObjectiveFailed {
		t.Fatalf("objective %s, want failed", o.Status)
	}
	if hk := taskByRef(tasks, "hold"); hk.Status != TaskFailed || hk.Error == "" {
		t.Errorf("hold = %+v", hk)
	}
	if got := taskByRef(tasks, "after").Status; got != TaskSkipped {
		t.Errorf("the step behind it is %s, want skipped", got)
	}
	if hold.runs.Load() != 1 || after.runs.Load() != 0 {
		t.Errorf("hold ran %d times, after %d; want 1 and 0", hold.runs.Load(), after.runs.Load())
	}
}

// Independent steps run side by side, never more than the objective allows,
// and several workers driving the same objective at once still run each
// step exactly once.
func TestObjectiveBoundsParallelWorkAcrossWorkers(t *testing.T) {
	f := newFixture(t, "aum_objective_parallel")
	ctx := context.Background()
	work, join := &sideEffect{delay: 40 * time.Millisecond}, &sideEffect{}
	eng := f.engine(t, nil, work.tool("work", TierRead, true), join.tool("join", TierRead, true))
	actor := f.a.asOwner()
	var steps []Step
	var all []string
	for i := range 6 {
		ref := fmt.Sprintf("work_%d", i)
		steps = append(steps, Step{Ref: ref, Tool: "work"})
		all = append(all, ref)
	}
	// work steps have the same tool and input, so each needs its own key:
	// the step's name, which is what the engine keys on.
	steps = append(steps, Step{Ref: "join", Tool: "join", After: all})
	obj := createOnly(t, eng, actor, "objective-parallel", Plan{Title: "Parallel", MaxParallel: 3, Steps: steps})

	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := eng.Drive(ctx, f.a.ws, obj.ID); err != nil {
				t.Errorf("Drive: %v", err)
			}
		}()
	}
	wg.Wait()
	o, _ := f.status(t, eng, actor, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s", o.Status)
	}
	if work.runs.Load() != 6 || join.runs.Load() != 1 {
		t.Errorf("work ran %d times, join %d; want 6 and 1", work.runs.Load(), join.runs.Load())
	}
	if p := work.peak.Load(); p > 3 || p < 2 {
		t.Errorf("peak concurrency %d, want 2 or 3", p)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key LIKE $2`,
		f.a.ws, fmt.Sprintf("aumobj-%d-%%", obj.ID)); n != 7 {
		t.Errorf("%d executions, want 7", n)
	}
}

// A retryable failure waits and tries again, up to the step's limit; a step
// that never works fails its objective and nothing behind it runs.
func TestObjectiveRetriesThenGivesUp(t *testing.T) {
	f := newFixture(t, "aum_objective_retry")
	ctx := context.Background()
	var calls atomic.Int32
	flaky := Tool{
		Name: "flaky", Tier: TierRead, Rerunnable: true,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			if calls.Add(1) < 3 {
				return nil, &Failure{Message: "The supplier is busy.", Retryable: true}
			}
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	broken := Tool{
		Name: "broken", Tier: TierRead, Rerunnable: true,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
			return nil, &Failure{Message: "Still busy.", Retryable: true}
		},
	}
	nothing := &sideEffect{}
	eng := f.engine(t, nil, flaky, broken, nothing.tool("nothing", TierRead, true))
	actor := f.a.asMember()

	good, _, _, err := eng.Submit(ctx, actor, "objective-retry-01", Plan{Title: "Works third time", Steps: []Step{{Ref: "a", Tool: "flaky"}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if o, _ := f.status(t, eng, actor, good.ID); o.Status != ObjectiveSucceeded || calls.Load() != 3 {
		t.Errorf("objective %s after %d calls", o.Status, calls.Load())
	}
	if n := f.count(t, `SELECT attempts FROM aum_executions WHERE idempotency_key = $1`, ExecKey(good.ID, "a")); n != 3 {
		t.Errorf("the executor counted %d attempts, want 3", n)
	}

	bad, _, _, err := eng.Submit(ctx, actor, "objective-retry-02", Plan{Title: "Never works", Steps: []Step{
		{Ref: "a", Tool: "broken", MaxAttempts: 2}, {Ref: "b", Tool: "nothing", After: []string{"a"}}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks := f.status(t, eng, actor, bad.ID)
	if o.Status != ObjectiveFailed || taskByRef(tasks, "a").Attempts != 2 || taskByRef(tasks, "a").Error != "Still busy." ||
		taskByRef(tasks, "b").Status != TaskSkipped || nothing.runs.Load() != 0 {
		t.Errorf("objective %s, a=%+v, b=%s, ran %d", o.Status, taskByRef(tasks, "a"), taskByRef(tasks, "b").Status, nothing.runs.Load())
	}
}

// Who may see, approve and cancel an objective, across businesses and
// within one, and what happens when the person who submitted it loses
// access mid-way.
func TestObjectiveAuthorityAndTenantBoundaries(t *testing.T) {
	f := newFixture(t, "aum_objective_authority")
	ctx := context.Background()
	gated := &sideEffect{}
	eng := f.engine(t, nil, gated.tool("gated", TierRead, true))
	member := f.a.asMember()
	plan := Plan{Title: "Gated", Steps: []Step{{Ref: "ok", Approval: true}, {Ref: "gated", Tool: "gated", After: []string{"ok"}}}}
	obj, _, _, err := eng.Submit(ctx, member, "objective-auth-01", plan)
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	// Another business: not found, never "forbidden", for every operation.
	for name, actor := range map[string]Actor{"owner of B": f.b.asOwner(), "member of B": f.b.asMember()} {
		if _, _, err := eng.Status(ctx, actor, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: status %v", name, err)
		}
		if _, err := eng.Trail(ctx, actor, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: trail %v", name, err)
		}
		if _, err := eng.Decide(ctx, actor, obj.ID, "ok", true); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: decide %v", name, err)
		}
		if _, _, err := eng.Cancel(ctx, actor, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: cancel %v", name, err)
		}
	}
	// Reaching into the other business's rows by hand finds nothing either.
	if _, _, err := eng.Store.Get(ctx, f.b.ws, obj.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("store read across businesses: %v", err)
	}
	if _, err := eng.Store.Approve(ctx, f.b.ws, f.b.owner.ID, obj.ID, "ok", true, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("store approval across businesses: %v", err)
	}
	// Someone who is not a member of the business named in their session.
	stranger := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
	if _, _, _, err := eng.Submit(ctx, stranger, "objective-auth-02", plan); !errors.Is(err, ErrDenied) {
		t.Errorf("a stranger submitted: %v", err)
	}
	if _, _, err := eng.Status(ctx, stranger, obj.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("a stranger read: %v", err)
	}
	if o, _ := f.status(t, eng, member, obj.ID); o.Status != ObjectiveRunning {
		t.Fatalf("objective %s", o.Status)
	}

	// The person who submitted it is removed from the business, then the
	// owner approves. The next step runs as that person, so it does not run.
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, f.a.member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Decide(ctx, f.a.asOwner(), obj.ID, "ok", true); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks, err := eng.Status(ctx, f.a.asOwner(), obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != ObjectiveFailed || taskByRef(tasks, "gated").Status != TaskFailed || gated.runs.Load() != 0 {
		t.Errorf("objective %s, gated %+v, ran %d", o.Status, taskByRef(tasks, "gated"), gated.runs.Load())
	}
	if _, _, err := eng.Status(ctx, member, obj.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("the removed member still reads it: %v", err)
	}

	// Cancelling: the owner stops a waiting objective; nothing runs after.
	other, _, _, err := eng.Submit(ctx, f.a.asOwner(), "objective-auth-03", plan)
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	co, ctasks, err := eng.Cancel(ctx, f.a.asOwner(), other.ID)
	if err != nil || co.Status != ObjectiveCancelled {
		t.Fatalf("cancel: %+v, %v", co, err)
	}
	for _, tk := range ctasks {
		if tk.Status != TaskCancelled {
			t.Errorf("%s is %s after cancel", tk.Ref, tk.Status)
		}
	}
	if _, err := eng.Decide(ctx, f.a.asOwner(), other.ID, "ok", true); !errors.Is(err, ErrNotAwaiting) {
		t.Errorf("approving a cancelled objective: %v", err)
	}
	eng.Wait()
	if gated.runs.Load() != 0 {
		t.Errorf("a cancelled objective ran a step")
	}
	if _, _, err := eng.Cancel(ctx, f.a.asOwner(), other.ID); err != nil {
		t.Errorf("cancelling twice: %v", err)
	}
	if st, err := eng.Summary(ctx, f.a.asOwner()); err != nil || st.Total != 2 || st.Failed != 1 || st.Cancelled != 1 {
		t.Errorf("summary = %+v, %v", st, err)
	}
	// B sees none of A's numbers.
	if st, err := eng.Summary(ctx, f.b.asOwner()); err != nil || st.Total != 0 {
		t.Errorf("B's summary = %+v, %v", st, err)
	}
}

// Plans that could not run are refused when submitted, before anything
// exists.
func TestObjectiveRefusesBadPlans(t *testing.T) {
	f := newFixture(t, "aum_objective_plans")
	ctx := context.Background()
	eng := f.engine(t, nil)
	for name, p := range map[string]Plan{
		"cycle":        {Title: "x", Steps: []Step{{Ref: "a", Tool: ToolSaleDraftStatus, After: []string{"b"}}, {Ref: "b", Tool: ToolSaleDraftStatus, After: []string{"a"}}}},
		"unknown tool": {Title: "x", Steps: []Step{{Ref: "a", Tool: "wire_money"}}},
	} {
		var pe *PlanError
		if _, _, _, err := eng.Submit(ctx, f.a.asOwner(), "objective-bad-001", p); !errors.As(err, &pe) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_objectives`); n != 0 {
		t.Errorf("%d objectives stored from refused plans", n)
	}
	// The same key for a different plan is refused, and the first stands.
	ok := Plan{Title: "ok", Steps: []Step{{Ref: "a", Tool: ToolSaleDraftStatus, Input: json.RawMessage(`{"draft_id":1}`)}}}
	if _, _, _, err := eng.Submit(ctx, f.a.asOwner(), "objective-same-01", ok); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	ok.Title = "changed"
	if _, _, _, err := eng.Submit(ctx, f.a.asOwner(), "objective-same-01", ok); !errors.Is(err, ErrKeyReused) {
		t.Errorf("same key, different plan: %v", err)
	}
	if _, _, _, err := eng.Submit(ctx, f.a.asMember(), "objective-same-01", Plan{Title: "ok", Steps: ok.Steps}); !errors.Is(err, ErrKeyReused) {
		t.Errorf("same key, different person: %v", err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_objectives`); n != 1 {
		t.Errorf("%d objectives, want 1", n)
	}
}

// The session list (#949): three independent sessions in one business, a
// fourth in another. An owner sees the business's sessions, a member only
// their own, nobody sees another business's, and blocked, search and paging
// come from the database.
func TestObjectiveSessionList(t *testing.T) {
	f := newFixture(t, "aum_objective_list")
	ctx := context.Background()
	look := &sideEffect{}
	eng := f.engine(t, nil, look.tool("look", TierRead, true))
	owner, member := f.a.asOwner(), f.a.asMember()
	submit := func(a Actor, key, title string, approval bool) Objective {
		t.Helper()
		steps := []Step{{Ref: "look", Tool: "look"}}
		if approval {
			steps = []Step{{Ref: "ok", Approval: true}, {Ref: "look", Tool: "look", After: []string{"ok"}}}
		}
		o, _, _, err := eng.Submit(ctx, a, key, Plan{Title: title, Steps: steps})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	web := submit(owner, "session-list-web", "Build a premium website", true)
	stock := submit(member, "session-list-stock", "Review inventory replenishment", false)
	spend := submit(owner, "session-list-spend", "Find 100% of expense savings", true)
	other := submit(f.b.asOwner(), "session-list-other", "Build a premium website", true)
	eng.Wait()
	if _, _, err := eng.Cancel(ctx, owner, spend.ID); err != nil {
		t.Fatal(err)
	}

	list := func(a Actor, lf ListFilter) []int64 {
		t.Helper()
		rows, err := eng.List(ctx, a, lf)
		if err != nil {
			t.Fatal(err)
		}
		ids := []int64{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	expect := func(name string, got []int64, want ...int64) {
		t.Helper()
		if want == nil {
			want = []int64{}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}

	rows, err := eng.List(ctx, owner, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	expect("owner", list(owner, ListFilter{}), spend.ID, stock.ID, web.ID)
	for _, r := range rows {
		switch r.ID {
		case web.ID:
			if r.Status != ObjectiveRunning || !r.Blocked || r.StepsDone != 0 || r.StepsTotal != 2 {
				t.Errorf("website session: %+v", r)
			}
		case stock.ID:
			if r.Status != ObjectiveSucceeded || r.Blocked || r.StepsDone != 1 || r.StepsTotal != 1 {
				t.Errorf("inventory session: %+v", r)
			}
		case spend.ID:
			if r.Status != ObjectiveCancelled || r.Blocked {
				t.Errorf("expense session: %+v", r)
			}
		}
	}
	expect("member sees only their own", list(member, ListFilter{}), stock.ID)
	expect("other business", list(f.b.asOwner(), ListFilter{}), other.ID)
	expect("member of other business", list(f.b.asMember(), ListFilter{}))

	expect("blocked", list(owner, ListFilter{Status: SessionBlocked}), web.ID)
	expect("running leaves out blocked", list(owner, ListFilter{Status: ObjectiveRunning}))
	expect("succeeded", list(owner, ListFilter{Status: ObjectiveSucceeded}), stock.ID)
	expect("cancelled", list(owner, ListFilter{Status: ObjectiveCancelled}), spend.ID)
	expect("search ignores case", list(owner, ListFilter{Query: "  WEBSITE "}), web.ID)
	expect("search treats % literally", list(owner, ListFilter{Query: "%"}), spend.ID)
	expect("search treats _ literally", list(owner, ListFilter{Query: "_"}))
	expect("first page", list(owner, ListFilter{Limit: 1}), spend.ID)
	expect("next page", list(owner, ListFilter{Limit: 1, Before: spend.ID}), stock.ID)
	expect("a member cannot widen to everyone", list(member, ListFilter{RequestedBy: f.a.owner.ID}), stock.ID)

	stranger := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
	if _, err := eng.List(ctx, stranger, ListFilter{}); !errors.Is(err, ErrDenied) {
		t.Errorf("a stranger listed sessions: %v", err)
	}
	var pe *PlanError
	if _, err := eng.List(ctx, owner, ListFilter{Status: "stopped"}); !errors.As(err, &pe) {
		t.Errorf("unknown status: %v", err)
	}
	if _, err := eng.List(ctx, owner, ListFilter{Query: strings.Repeat("a", 121)}); !errors.As(err, &pe) {
		t.Errorf("long search: %v", err)
	}
}
