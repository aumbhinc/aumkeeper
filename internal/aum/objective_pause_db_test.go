package aum

// Pause and resume on Postgres through the real executor (#953): the
// migration's status and event values, no dispatch while paused, resume
// from where it stopped, cancel while paused, other businesses refused, and
// a restart that leaves a paused session paused. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestObjectivePauseAndResumeOnPostgres(t *testing.T) {
	f := newFixture(t, "aum_objective_pause")
	ctx := context.Background()
	first, second := &sideEffect{started: make(chan struct{}, 1), block: make(chan struct{})}, &sideEffect{}
	eng := f.engine(t, nil, first.tool("first", TierRead, true), second.tool("second", TierRead, true))
	member := f.a.asMember()

	obj, _, _, err := eng.Submit(ctx, member, "objective-pause-01", Plan{Title: "Hold me", Steps: []Step{
		{Ref: "first", Tool: "first"}, {Ref: "second", Tool: "second", After: []string{"first"}}}})
	if err != nil {
		t.Fatal(err)
	}
	<-first.started

	// Another business, and another member of this one, cannot pause it.
	if _, _, err := eng.Pause(ctx, f.b.asOwner(), obj.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business paused: %v", err)
	}
	if _, err := eng.Store.Pause(ctx, f.b.ws, f.b.owner.ID, obj.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("the store paused across businesses: %v", err)
	}
	if o, _ := f.status(t, eng, member, obj.ID); o.Status != ObjectiveRunning {
		t.Fatalf("session is %s after refused pauses", o.Status)
	}

	po, _, err := eng.Pause(ctx, member, obj.ID)
	if err != nil || po.Status != ObjectivePaused {
		t.Fatalf("pause: %+v, %v", po, err)
	}
	if _, _, err := eng.Resume(ctx, f.b.asOwner(), obj.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business resumed: %v", err)
	}
	// The step that was running finishes; nothing new starts.
	close(first.block)
	eng.Wait()
	o, tasks := f.status(t, eng, member, obj.ID)
	if o.Status != ObjectivePaused || taskByRef(tasks, "first").Status != TaskSucceeded ||
		taskByRef(tasks, "second").Status != TaskPending || second.runs.Load() != 0 {
		t.Fatalf("while paused: session %s, first %s, second %s, second ran %d",
			o.Status, taskByRef(tasks, "first").Status, taskByRef(tasks, "second").Status, second.runs.Load())
	}
	// A sweep, even long after, leaves it alone.
	if n, err := eng.ResumeOpen(ctx); err != nil || n != 0 {
		t.Errorf("ResumeOpen on a paused session = %d, %v", n, err)
	}
	if err := eng.Drive(ctx, f.a.ws, obj.ID); err != nil {
		t.Fatal(err)
	}
	if second.runs.Load() != 0 {
		t.Fatal("a step started while paused")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM aum_objectives WHERE id = $1 AND status = 'paused'`, obj.ID); got != 1 {
		t.Fatalf("the paused status was not stored")
	}

	// Resume continues from where it stopped.
	if ro, _, err := eng.Resume(ctx, member, obj.ID); err != nil || ro.Status != ObjectiveRunning {
		t.Fatalf("resume: %+v, %v", ro, err)
	}
	eng.Wait()
	o, _ = f.status(t, eng, member, obj.ID)
	if o.Status != ObjectiveSucceeded || first.runs.Load() != 1 || second.runs.Load() != 1 {
		t.Fatalf("after resume: session %s, first ran %d, second ran %d", o.Status, first.runs.Load(), second.runs.Load())
	}
	trail, _ := eng.Trail(ctx, member, obj.ID)
	var paused, resumed bool
	for _, e := range trail {
		paused = paused || (e.Event == "paused" && e.ActorID == member.UserID)
		resumed = resumed || (e.Event == "resumed" && e.ActorID == member.UserID)
	}
	if !paused || !resumed {
		t.Errorf("the trail does not show who paused and resumed: %+v", trail)
	}
	if _, _, err := eng.Pause(ctx, member, obj.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("pausing a finished session: %v", err)
	}
}

// A step whose outcome was lost, paused and left past its lease (a
// restart), stays paused, and resuming does not run it again.
func TestObjectiveRestartWhilePausedStaysPausedOnPostgres(t *testing.T) {
	f := newFixture(t, "aum_objective_pause_restart")
	ctx := context.Background()
	ship, tell := &sideEffect{}, &sideEffect{}
	lossy := &lossyObjectives{PGObjectives: NewPGObjectives(f.pool)}
	lossy.drop.Store(1)
	eng := f.engine(t, lossy, ship.tool("ship", TierDraft, false), tell.tool("tell", TierRead, true))
	member := f.a.asMember()

	obj, _, _, err := eng.Submit(ctx, member, "objective-pause-02", Plan{Title: "Ship it", Steps: []Step{
		{Ref: "ship", Tool: "ship"}, {Ref: "tell", Tool: "tell", After: []string{"ship"}}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if o, tasks := f.status(t, eng, member, obj.ID); o.Status != ObjectiveRunning || taskByRef(tasks, "ship").Status != TaskRunning {
		t.Fatalf("after the lost outcome: %s, ship %s", o.Status, taskByRef(tasks, "ship").Status)
	}
	if _, _, err := eng.Pause(ctx, member, obj.ID); err != nil {
		t.Fatal(err)
	}

	// The restart: the lease ends, and a fresh engine on the same database
	// sweeps for work.
	if _, err := f.pool.Exec(ctx, `UPDATE aum_objective_tasks SET lease_until = NOW() - interval '1 minute'
		WHERE objective_id = $1 AND status = 'running'`, obj.ID); err != nil {
		t.Fatal(err)
	}
	restarted := f.engine(t, nil, ship.tool("ship", TierDraft, false), tell.tool("tell", TierRead, true))
	if n, err := restarted.ResumeOpen(ctx); err != nil || n != 0 {
		t.Fatalf("ResumeOpen after the restart = %d, %v", n, err)
	}
	o, _ := f.status(t, restarted, member, obj.ID)
	if o.Status != ObjectivePaused || ship.runs.Load() != 1 || tell.runs.Load() != 0 {
		t.Fatalf("after the restart: session %s, ship ran %d, tell ran %d", o.Status, ship.runs.Load(), tell.runs.Load())
	}

	if _, _, err := restarted.Resume(ctx, member, obj.ID); err != nil {
		t.Fatal(err)
	}
	restarted.Wait()
	o, _ = f.status(t, restarted, member, obj.ID)
	if o.Status != ObjectiveSucceeded || ship.runs.Load() != 1 || tell.runs.Load() != 1 {
		t.Fatalf("after resuming: session %s, ship ran %d, tell ran %d", o.Status, ship.runs.Load(), tell.runs.Load())
	}
}

func TestObjectiveCancelWhilePausedOnPostgres(t *testing.T) {
	f := newFixture(t, "aum_objective_pause_cancel")
	ctx := context.Background()
	gated := &sideEffect{}
	eng := f.engine(t, nil, gated.tool("gated", TierRead, true))
	member := f.a.asMember()
	obj, _, _, err := eng.Submit(ctx, member, "objective-pause-03", Plan{Title: "Gated", Steps: []Step{
		{Ref: "ok", Approval: true}, {Ref: "gated", Tool: "gated", After: []string{"ok"}}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	if _, _, err := eng.Pause(ctx, member, obj.ID); err != nil {
		t.Fatal(err)
	}
	co, tasks, err := eng.Cancel(ctx, f.a.asOwner(), obj.ID)
	if err != nil || co.Status != ObjectiveCancelled {
		t.Fatalf("cancel while paused: %+v, %v", co, err)
	}
	for _, tk := range tasks {
		if tk.Status != TaskCancelled {
			t.Errorf("%s is %s after cancel", tk.Ref, tk.Status)
		}
	}
	if _, _, err := eng.Resume(ctx, member, obj.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("resuming a cancelled session: %v", err)
	}
	eng.Wait()
	if gated.runs.Load() != 0 {
		t.Error("a step ran after the session was cancelled")
	}
}
