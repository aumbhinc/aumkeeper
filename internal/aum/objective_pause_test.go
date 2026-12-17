package aum

// Pause and resume (#953) on the in-memory store: pausing stops dispatch
// and lets running steps finish, resuming continues without repeating a
// side effect, a paused session can be cancelled, only the people who may
// see a session can pause it, and a restart leaves it paused.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func (m *memStore) Pause(_ context.Context, ws, actor int, id int64, now time.Time) (Objective, error) {
	return m.move(ws, actor, id, ObjectiveRunning, ObjectivePaused, "paused")
}

func (m *memStore) Resume(_ context.Context, ws, actor int, id int64, now time.Time) (Objective, error) {
	return m.move(ws, actor, id, ObjectivePaused, ObjectiveRunning, "resumed")
}

func (m *memStore) move(ws, actor int, id int64, from, to, event string) (Objective, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, err := m.obj(ws, id)
	if err != nil {
		return Objective{}, err
	}
	switch o.Status {
	case to:
		return *o, nil
	case from:
	default:
		return Objective{}, ErrFinished
	}
	o.Status = to
	if to == ObjectivePaused {
		o.Interventions++
	}
	m.ev(id, actor, "", event, "")
	return *o, nil
}

func TestPauseStopsDispatchAndResumeContinues(t *testing.T) {
	r := newRig(t, "slow", "next")
	release := make(chan struct{})
	started := make(chan struct{})
	r.runner.tools["slow"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		close(started)
		<-release
		return json.RawMessage(`{}`), nil
	}
	actor := r.as(wsA, memberA)
	ctx := context.Background()
	obj, _, _, err := r.create(ctx, actor, "objective-0101",
		Plan{Title: "Pausable", Steps: []Step{step("slow", "slow"), step("next", "next", "slow")}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.eng.Drive(ctx, wsA, obj.ID) }()
	<-started

	po, _, err := r.eng.Pause(ctx, actor, obj.ID)
	if err != nil || po.Status != ObjectivePaused {
		t.Fatalf("pause: %+v, %v", po, err)
	}
	// Pausing twice changes nothing and counts once.
	if po, _, err := r.eng.Pause(ctx, actor, obj.ID); err != nil || po.Status != ObjectivePaused || po.Interventions != 1 {
		t.Fatalf("second pause: %+v, %v", po, err)
	}
	// The step that was already running finishes; the next one never starts.
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := r.store.status(t, obj.ID, "slow"); got != TaskSucceeded {
		t.Errorf("the running step is %s, want succeeded", got)
	}
	if got := r.store.status(t, obj.ID, "next"); got != TaskPending {
		t.Errorf("the next step is %s, want pending", got)
	}
	if n := r.runner.ran(ExecKey(obj.ID, "next")); n != 0 {
		t.Fatalf("a step started while paused (%d runs)", n)
	}
	// Neither a direct drive nor the worker's sweep starts anything.
	r.clock.Advance(time.Hour)
	if err := r.eng.Drive(ctx, wsA, obj.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := r.eng.ResumeOpen(ctx); err != nil || n != 0 {
		t.Errorf("ResumeOpen on a paused session = %d, %v", n, err)
	}
	if o, _, _ := r.eng.Status(ctx, actor, obj.ID); o.Status != ObjectivePaused {
		t.Fatalf("session is %s, want paused", o.Status)
	}
	if n := r.runner.ran(ExecKey(obj.ID, "next")); n != 0 {
		t.Fatalf("a step started while paused (%d runs)", n)
	}

	// Resume continues from where it stopped, without running slow again.
	ro, _, err := r.eng.Resume(ctx, actor, obj.ID)
	if err != nil || ro.Status != ObjectiveRunning {
		t.Fatalf("resume: %+v, %v", ro, err)
	}
	r.eng.Wait()
	o, _, _ := r.eng.Status(ctx, actor, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("session %s after resuming; events %v", o.Status, r.store.eventKinds(obj.ID, ""))
	}
	if r.runner.ran(ExecKey(obj.ID, "slow")) != 1 || r.runner.ran(ExecKey(obj.ID, "next")) != 1 {
		t.Errorf("slow ran %d, next ran %d; each must run once",
			r.runner.ran(ExecKey(obj.ID, "slow")), r.runner.ran(ExecKey(obj.ID, "next")))
	}
	kinds := r.store.eventKinds(obj.ID, "")
	if !slices.Contains(kinds, "paused") || !slices.Contains(kinds, "resumed") {
		t.Errorf("the trail does not show the pause and resume: %v", kinds)
	}
	// A finished session cannot be paused or resumed.
	if ro, _, err := r.eng.Resume(ctx, actor, obj.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("resuming a finished session: %+v, %v", ro, err)
	}
	if _, _, err := r.eng.Pause(ctx, actor, obj.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("pausing a finished session: %v", err)
	}
}

func TestCancelWhilePaused(t *testing.T) {
	r := newRig(t, "after")
	ctx := context.Background()
	actor := r.as(wsA, memberA)
	obj := r.submit(t, actor, "objective-0102",
		Plan{Title: "Gated", Steps: []Step{{Ref: "ok", Approval: true}, step("after", "after", "ok")}})
	if _, _, err := r.eng.Pause(ctx, actor, obj.ID); err != nil {
		t.Fatal(err)
	}
	// A decision waits for the session to be resumed.
	if _, err := r.eng.Decide(ctx, actor, obj.ID, "ok", true); !errors.Is(err, ErrNotAwaiting) {
		t.Errorf("approving a paused session: %v", err)
	}
	co, tasks, err := r.eng.Cancel(ctx, r.as(wsA, ownerA), obj.ID)
	if err != nil || co.Status != ObjectiveCancelled {
		t.Fatalf("cancel while paused: %+v, %v", co, err)
	}
	for _, tk := range tasks {
		if tk.Status != TaskCancelled {
			t.Errorf("%s is %s after cancel", tk.Ref, tk.Status)
		}
	}
	if _, _, err := r.eng.Resume(ctx, actor, obj.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("resuming a cancelled session: %v", err)
	}
	r.eng.Wait()
	if r.runner.ran(ExecKey(obj.ID, "after")) != 0 {
		t.Error("a step ran after the session was cancelled")
	}
}

func TestOnlyThoseWhoSeeASessionMayPauseIt(t *testing.T) {
	r := newRig(t, "after")
	ctx := context.Background()
	plan := Plan{Title: "Gated", Steps: []Step{{Ref: "ok", Approval: true}, step("after", "after", "ok")}}
	obj := r.submit(t, r.as(wsA, memberA), "objective-0103", plan)

	for name, actor := range map[string]Actor{
		"another business's owner": r.as(wsB, ownerB),
		"another member":           r.as(wsA, memberA2),
	} {
		if _, _, err := r.eng.Pause(ctx, actor, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s paused: %v", name, err)
		}
		if _, _, err := r.eng.Resume(ctx, actor, obj.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s resumed: %v", name, err)
		}
	}
	if _, err := r.store.Pause(ctx, wsB, ownerB, obj.ID, r.clock.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("the store paused across businesses: %v", err)
	}
	if o, _, _ := r.eng.Status(ctx, r.as(wsA, ownerA), obj.ID); o.Status != ObjectiveRunning {
		t.Fatalf("session is %s after refused pauses", o.Status)
	}
	// A person who is no longer in the business is refused outright.
	if _, _, err := r.eng.Pause(ctx, Actor{WorkspaceID: wsA, UserID: 999}, obj.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("a stranger paused: %v", err)
	}
	// An owner may pause and resume anyone's session.
	if o, _, err := r.eng.Pause(ctx, r.as(wsA, ownerA), obj.ID); err != nil || o.Status != ObjectivePaused {
		t.Fatalf("owner pause: %+v, %v", o, err)
	}
	// Resuming still needs the same rights.
	if _, _, err := r.eng.Resume(ctx, r.as(wsB, ownerB), obj.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business resumed: %v", err)
	}
	if o, _, err := r.eng.Resume(ctx, r.as(wsA, memberA), obj.ID); err != nil || o.Status != ObjectiveRunning {
		t.Fatalf("the requester resumed: %+v, %v", o, err)
	}
	r.eng.Wait()
}

// A step cut off while the session is paused, whose outcome was lost, is
// not run a second time when the session resumes: the executor's record
// answers it. A restart in between leaves the session paused.
func TestPausedSessionStaysPausedAfterRestartAndDoesNotRepeatAStep(t *testing.T) {
	r := newRig(t, "pay", "tell")
	r.store.dropComplete = 1 // pay's outcome is lost, as when a process dies
	ctx := context.Background()
	actor := r.as(wsA, memberA)
	obj, _, _, err := r.create(ctx, actor, "objective-0104",
		Plan{Title: "Pay", Steps: []Step{step("pay", "pay"), step("tell", "tell", "pay")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Drive(ctx, wsA, obj.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.store.status(t, obj.ID, "pay"); got != TaskRunning {
		t.Fatalf("pay is %s, want running (outcome lost)", got)
	}
	if _, _, err := r.eng.Pause(ctx, actor, obj.ID); err != nil {
		t.Fatal(err)
	}

	// The restart: the lease ends and the worker sweeps.
	r.clock.Advance(r.eng.lease() + time.Second)
	if n, err := r.eng.ResumeOpen(ctx); err != nil || n != 0 {
		t.Fatalf("ResumeOpen on a paused session = %d, %v", n, err)
	}
	o, _, _ := r.eng.Status(ctx, actor, obj.ID)
	if o.Status != ObjectivePaused || r.runner.ran(ExecKey(obj.ID, "tell")) != 0 {
		t.Fatalf("after the restart: session %s, tell ran %d", o.Status, r.runner.ran(ExecKey(obj.ID, "tell")))
	}

	if _, _, err := r.eng.Resume(ctx, actor, obj.ID); err != nil {
		t.Fatal(err)
	}
	r.eng.Wait()
	o, _, _ = r.eng.Status(ctx, actor, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("session %s after resuming; events %v", o.Status, r.store.eventKinds(obj.ID, ""))
	}
	if got := r.runner.ran(ExecKey(obj.ID, "pay")); got != 1 {
		t.Errorf("the side effect happened %d times, want exactly once", got)
	}
	if got := r.runner.ran(ExecKey(obj.ID, "tell")); got != 1 {
		t.Errorf("tell ran %d times, want once", got)
	}
}

func TestPausedIsAListFilter(t *testing.T) {
	r := newRig(t, "after")
	ctx := context.Background()
	actor := r.as(wsA, ownerA)
	plan := Plan{Title: "Gated", Steps: []Step{{Ref: "ok", Approval: true}, step("after", "after", "ok")}}
	held := r.submit(t, actor, "objective-0105", plan)
	r.submit(t, actor, "objective-0106", plan)
	if _, _, err := r.eng.Pause(ctx, actor, held.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := r.eng.List(ctx, actor, ListFilter{Status: ObjectivePaused})
	if err != nil || len(rows) != 1 || rows[0].ID != held.ID || rows[0].Blocked {
		t.Errorf("paused list: %+v, %v", rows, err)
	}
	rows, err = r.eng.List(ctx, actor, ListFilter{Status: SessionBlocked})
	if err != nil || len(rows) != 1 || rows[0].ID == held.ID {
		t.Errorf("a paused session shows as needing approval: %+v, %v", rows, err)
	}
}
