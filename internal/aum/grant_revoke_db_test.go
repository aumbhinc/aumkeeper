package aum

// Revoking a specialist's grant takes effect at once (#914), against a real
// database: nothing that has not started yet runs under it, whether it is a
// new request, a replay of a finished one, a retry, or a step an objective
// still has queued; every refusal is on the grant's audit trail; and a
// grant never reaches another business.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// leaver is someone who was on A's team, submitted an objective there,
// left, and now holds a specialist's grant from A's owner for record_sale.
func (f *fixture) leaver(t *testing.T, email string) domain.User {
	t.Helper()
	u, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`,
		f.a.ws, u.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

func (f *fixture) leave(t *testing.T, ex *Executor, u domain.User, tools ...string) Grant {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, f.a.ws, u.ID); err != nil {
		t.Fatal(err)
	}
	g, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: u.ID, Tools: tools,
		Consent: "Ring up phone orders while they are away.", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// queuedStepRefused checks that the objective's step ref never reached the
// executor and that the objective says why.
func (f *fixture) queuedStepRefused(t *testing.T, eng *Engine, obj Objective, ref string, g Grant) {
	t.Helper()
	ctx := context.Background()
	o, tasks, err := eng.Status(ctx, f.a.asOwner(), obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	step := taskByRef(tasks, ref)
	if o.Status != ObjectiveFailed || step.Status != TaskFailed || !strings.Contains(step.Error, "no longer allowed") {
		t.Errorf("objective %s, %s = %+v", o.Status, ref, step)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key = $2`, f.a.ws, ExecKey(obj.ID, ref)); n != 0 {
		t.Errorf("the queued step %s reached the executor (%d executions)", ref, n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_access_events WHERE grant_id = $1 AND event = 'used'`, g.ID); n != 0 {
		t.Errorf("the grant was used %d times by the objective", n)
	}
	trail, err := eng.Trail(ctx, f.a.asOwner(), obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range trail {
		found = found || (ev.TaskRef == ref && ev.Event == TaskFailed && strings.Contains(ev.Detail, "no longer allowed"))
	}
	if !found {
		t.Errorf("the objective's trail does not record the refusal: %+v", trail)
	}
}

// Revoke while an objective is running: the step underway finishes, and
// the step queued behind it does not run, then or on any later dispatch.
func TestRevokeDuringARunningObjective(t *testing.T) {
	f := newFixture(t, "aum_revoke_objective")
	ctx := context.Background()
	first := &sideEffect{started: make(chan struct{}, 1), block: make(chan struct{})}
	eng := f.engine(t, nil, first.tool("count_stock", TierRead, true))
	ex := eng.Runner.(*Executor)
	u := f.leaver(t, "leaver@helpers.example")
	plan := Plan{Title: "Count, then ring up", Steps: []Step{
		{Ref: "count", Tool: "count_stock"},
		{Ref: "sale", Tool: ToolRecordSale, Input: saleInput(f.a.tea.ID, 1), After: []string{"count"}},
	}}
	obj, _, _, err := eng.Submit(ctx, Actor{WorkspaceID: f.a.ws, UserID: u.ID}, "revoke-obj-0001", plan)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-first.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first step never started")
	}
	// While the first step runs, the person leaves the team and the owner
	// grants them record_sale, then revokes it. Revoking does not wait for
	// the running step.
	g := f.leave(t, ex, u, ToolRecordSale)
	done := make(chan error, 1)
	go func() { _, err := ex.RevokeAccess(ctx, f.a.asOwner(), g.ID); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("revoking waited for a running step")
	}
	close(first.block)
	eng.Wait()
	if first.runs.Load() != 1 {
		t.Errorf("the first step ran %d times", first.runs.Load())
	}
	f.queuedStepRefused(t, eng, obj, "sale", g)
	// A later worker finds nothing left to run.
	if _, err := eng.ResumeOpen(ctx); err != nil {
		t.Fatal(err)
	}
	f.queuedStepRefused(t, eng, obj, "sale", g)
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1 AND created_by = $2`, f.a.ws, u.ID); n != 0 {
		t.Errorf("%d drafts made after revocation", n)
	}
	ev, err := f.store.AccessEvents(ctx, f.a.ws, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ev, "|"); got != "granted:record_sale|revoked" {
		t.Errorf("access events = %s", got)
	}
}

// Objectives run only for members. A person's objective queued while they
// were on the team does not carry on under a specialist's grant they hold
// later, live or not: the owner granted them tools to use themselves, not
// their old objectives.
func TestQueuedObjectiveStepNeverRunsUnderAGrant(t *testing.T) {
	f := newFixture(t, "aum_grant_objective")
	ctx := context.Background()
	eng := f.engine(t, nil)
	ex := eng.Runner.(*Executor)
	u := f.leaver(t, "former@helpers.example")
	plan := Plan{Title: "Ring up after a check", Steps: []Step{
		{Ref: "ok", Approval: true},
		{Ref: "sale", Tool: ToolRecordSale, Input: saleInput(f.a.tea.ID, 1), After: []string{"ok"}},
	}}
	obj, _, _, err := eng.Submit(ctx, Actor{WorkspaceID: f.a.ws, UserID: u.ID}, "grant-obj-00001", plan)
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	g := f.leave(t, ex, u, ToolRecordSale)
	// The grant is live and names the tool: the person can use it directly.
	if r, err := ex.Execute(ctx, Actor{WorkspaceID: f.a.ws, UserID: u.ID}, ToolRecordSale, "direct-sale-01", saleInput(f.a.tea.ID, 1)); err != nil || r.Status != StatusSucceeded {
		t.Fatalf("direct use under the grant: %+v, %v", r, err)
	}
	if _, err := eng.Decide(ctx, f.a.asOwner(), obj.ID, "ok", true); err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND idempotency_key = $2`, f.a.ws, ExecKey(obj.ID, "sale")); n != 0 {
		t.Fatalf("the objective's step ran under the grant")
	}
	o, tasks, err := eng.Status(ctx, f.a.asOwner(), obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s := taskByRef(tasks, "sale"); o.Status != ObjectiveFailed || s.Status != TaskFailed {
		t.Errorf("objective %s, sale %+v", o.Status, s)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_access_events WHERE grant_id = $1 AND event = 'used'`, g.ID); n != 1 {
		t.Errorf("grant used %d times, want only the direct request", n)
	}
}

// After revocation no request runs under the grant: not a new one, not a
// replay of one that finished (its stored result is not handed back), not
// a retry, and not a start that raced the revocation. A run already
// underway when the owner revoked finishes; revoking does not wait for it.
// Each refusal is written to the grant's audit trail, in its own business.
func TestRevokedGrantRefusesEveryLaterRunAndAuditsIt(t *testing.T) {
	f := newFixture(t, "aum_revoke_audit")
	ctx := context.Background()
	slow := &sideEffect{started: make(chan struct{}, 1), block: make(chan struct{})}
	check := slow.tool("slow_check", TierRead, true)
	check.Specialists = true
	ex := f.executor(t, check)
	spec, err := repository.NewAccountRepository(repository.New(f.pool)).UpsertUser(ctx, "contractor@helpers.example")
	if err != nil {
		t.Fatal(err)
	}
	asSpec := Actor{WorkspaceID: f.a.ws, UserID: spec.ID, Role: domain.RoleOwner} // the session's claim is ignored
	g, err := ex.GrantAccess(ctx, f.a.asOwner(), Grant{SpecialistID: spec.ID, Tools: []string{ToolRecordSale, "slow_check"},
		Consent: "Help ring up and check orders this week.", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	sale, err := ex.Execute(ctx, asSpec, ToolRecordSale, "contract-sale-1", saleInput(f.a.tea.ID, 1))
	if err != nil || sale.Status != StatusSucceeded {
		t.Fatalf("sale under the grant: %+v, %v", sale, err)
	}

	// A run underway: the owner revokes while it runs.
	type outcome struct {
		r   Result
		err error
	}
	running := make(chan outcome, 1)
	go func() {
		r, err := ex.Execute(ctx, asSpec, "slow_check", "contract-chk-01", json.RawMessage(`{}`))
		running <- outcome{r, err}
	}()
	select {
	case <-slow.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the check never started")
	}
	revoked := make(chan error, 1)
	go func() { _, err := ex.RevokeAccess(ctx, f.a.asOwner(), g.ID); revoked <- err }()
	select {
	case err := <-revoked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("revoking waited for a running request")
	}
	close(slow.block)
	if o := <-running; o.err != nil || o.r.Status != StatusSucceeded {
		t.Fatalf("the run underway: %+v, %v", o.r, o.err)
	}

	// Nothing more runs under it.
	if _, err := ex.Execute(ctx, asSpec, ToolRecordSale, "contract-sale-2", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("new request after revocation: %v", err)
	}
	if r, err := ex.Execute(ctx, asSpec, ToolRecordSale, "contract-sale-1", saleInput(f.a.tea.ID, 1)); !errors.Is(err, ErrDenied) || r.Output != nil {
		t.Errorf("replay of a finished request after revocation: %+v, %v", r, err)
	}
	if _, err := ex.Execute(ctx, asSpec, "slow_check", "contract-chk-01", json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("replay of the run that was underway: %v", err)
	}
	if _, err := ex.Status(ctx, asSpec, "contract-sale-1"); !errors.Is(err, ErrDenied) {
		t.Errorf("status after revocation: %v", err)
	}
	// A retry that already passed the executor's check is refused by the
	// store, under the grant's lock, for an existing key as for a new one.
	if _, err := f.pool.Exec(ctx, `UPDATE aum_executions SET status = 'failed', retryable = true WHERE workspace_id = $1 AND idempotency_key = 'contract-chk-01'`,
		f.a.ws); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, run, err := f.store.Begin(ctx, Start{WorkspaceID: f.a.ws, ActorID: spec.ID, Tool: "slow_check", Key: "contract-chk-01",
		InputHash: inputHash("slow_check", json.RawMessage(`{}`)), Input: json.RawMessage(`{}`), Rerunnable: true,
		Now: now, LeaseUntil: now.Add(time.Minute), GrantID: g.ID})
	if !errors.Is(err, ErrDenied) || run {
		t.Errorf("retry under a revoked grant: run=%v err=%v", run, err)
	}
	if slow.runs.Load() != 1 {
		t.Errorf("the check ran %d times", slow.runs.Load())
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_executions WHERE workspace_id = $1 AND requested_by = $2`, f.a.ws, spec.ID); n != 2 {
		t.Errorf("%d executions by the specialist, want the 2 from before revocation", n)
	}

	// The grant never worked in another business, and its refusals there
	// are not written to A's trail or B's.
	inB := Actor{WorkspaceID: f.b.ws, UserID: spec.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, inB, ToolRecordSale, "contract-in-b-1", saleInput(f.b.tea.ID, 1)); !errors.Is(err, ErrDenied) {
		t.Errorf("A's grant used in B: %v", err)
	}
	_, run, err = f.store.Begin(ctx, Start{WorkspaceID: f.b.ws, ActorID: spec.ID, Tool: ToolRecordSale, Key: "contract-in-b-2",
		InputHash: "x", Input: saleInput(f.b.tea.ID, 1), Now: now, LeaseUntil: now.Add(time.Minute), GrantID: g.ID})
	if !errors.Is(err, ErrDenied) || run {
		t.Errorf("A's grant started a run in B: run=%v err=%v", run, err)
	}

	ev, err := f.store.AccessEvents(ctx, f.a.ws, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := "granted:record_sale,slow_check|used:record_sale|used:slow_check|revoked|" +
		"refused:record_sale|refused:record_sale|refused:slow_check|refused:slow_check"
	if got := strings.Join(ev, "|"); got != want {
		t.Errorf("access events\n got %s\nwant %s", got, want)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM aum_access_events WHERE workspace_id = $1`, f.b.ws); n != 0 {
		t.Errorf("%d access events in B", n)
	}
	var actor int
	if err := f.pool.QueryRow(ctx, `SELECT actor_id FROM aum_access_events WHERE grant_id = $1 AND event = 'refused' ORDER BY id LIMIT 1`,
		g.ID).Scan(&actor); err != nil || actor != spec.ID {
		t.Errorf("refusal recorded for %d, %v", actor, err)
	}
}
