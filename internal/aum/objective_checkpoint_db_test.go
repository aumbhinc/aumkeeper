package aum

// Step checkpoints on Postgres through the real engine and executor (#917):
// a step cut off between checkpoints, by a stopped worker or a dead process,
// or failing for a while, resumes after its last saved stage without doing a
// finished stage again; a finished step never runs again; and a checkpoint
// is read and written only by its own task, objective and business.
// Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stagedTool is a rerunnable tool that builds a page in three stages,
// counting how often each stage really ran.
type stagedTool struct {
	draft, images, publish atomic.Int32
	// holdImages keeps the first run of the images stage until its
	// context ends; failImages makes it fail retryably instead.
	holdImages, failImages bool
	started                chan struct{}

	mu        sync.Mutex
	imagesGot []string // the state each images run started from
}

func (s *stagedTool) tool(name string) Tool {
	return Tool{
		Name: name, Tier: TierRead, Rerunnable: true,
		Authorize: func(context.Context, Actor) error { return nil },
		Run: func(ctx context.Context, _ Actor, input json.RawMessage) (json.RawMessage, error) {
			return RunStages(ctx, input,
				Stage{Name: "draft", Run: func(context.Context, json.RawMessage) (json.RawMessage, error) {
					s.draft.Add(1)
					return json.RawMessage(`{"page":"draft-1"}`), nil
				}},
				Stage{Name: "images", Run: func(ctx context.Context, state json.RawMessage) (json.RawMessage, error) {
					n := s.images.Add(1)
					s.mu.Lock()
					s.imagesGot = append(s.imagesGot, string(state))
					s.mu.Unlock()
					if n == 1 && s.holdImages {
						s.started <- struct{}{}
						<-ctx.Done()
						return nil, ctx.Err()
					}
					if n == 1 && s.failImages {
						return nil, &Failure{Message: "The image service is busy.", Retryable: true}
					}
					return json.RawMessage(`{"page":"draft-1","images":3}`), nil
				}},
				Stage{Name: "publish", Run: func(_ context.Context, state json.RawMessage) (json.RawMessage, error) {
					s.publish.Add(1)
					return json.RawMessage(`{"published":true}`), nil
				}},
			)
		},
	}
}

func (s *stagedTool) counts() [3]int32 {
	return [3]int32{s.draft.Load(), s.images.Load(), s.publish.Load()}
}

// checkpointOf reads a task's stored checkpoint stage and data.
func checkpointOf(t *testing.T, f *fixture, objectiveID int64, ref string) (string, string) {
	t.Helper()
	var stage string
	var data *string
	if err := f.pool.QueryRow(context.Background(), `SELECT checkpoint_stage, checkpoint::text FROM aum_objective_tasks
		WHERE objective_id = $1 AND ref = $2`, objectiveID, ref).Scan(&stage, &data); err != nil {
		t.Fatal(err)
	}
	if data == nil {
		return stage, ""
	}
	return stage, *data
}

// A worker is stopped (or the process dies) while the second of three
// stages runs. After the lease ends, the step runs again from its
// checkpoint: the first stage is not done again, the second starts from
// what the first saved, and the step and the objective finish. Once done,
// nothing runs again.
func TestStepResumesFromItsLastCheckpointAfterACrash(t *testing.T) {
	f := newFixture(t, "aum_step_checkpoint_crash")
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// dead leaves the executor's record running, as when the process
		// dies without storing anything; otherwise the worker was stopped
		// and stored the cut-off run as interrupted.
		dead bool
	}{{"stopped worker", false}, {"dead process", true}} {
		t.Run(tc.name, func(t *testing.T) {
			build := &stagedTool{holdImages: true, started: make(chan struct{}, 1)}
			after := &sideEffect{}
			eng := f.engine(t, nil, build.tool("build"), after.tool("after", TierRead, true))
			actor := f.a.asMember()
			obj := createOnly(t, eng, actor, "objective-checkpoint-"+map[bool]string{false: "stop", true: "dead"}[tc.dead],
				Plan{Title: "Build a page", Steps: []Step{
					{Ref: "build", Tool: "build"}, {Ref: "after", Tool: "after", After: []string{"build"}}}})

			run, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- eng.Drive(run, f.a.ws, obj.ID) }()
			select {
			case <-build.started:
			case <-time.After(10 * time.Second):
				t.Fatal("the images stage never started")
			}
			if stage, data := checkpointOf(t, f, obj.ID, "build"); stage != "draft" || data != `{"page": "draft-1"}` {
				t.Fatalf("checkpoint while images runs = %q %s, want draft", stage, data)
			}
			stop()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("Drive returned %v", err)
			}
			_, tasks := f.status(t, eng, actor, obj.ID)
			if got := taskByRef(tasks, "build").Status; got != TaskRunning {
				t.Fatalf("the cut-off step is %s, want running until its lease ends", got)
			}

			// The lease ends; with a dead process the executor's record is
			// still running too, and its lease ends as well.
			if _, err := f.pool.Exec(ctx, `UPDATE aum_objective_tasks SET lease_until = NOW() - interval '1 minute'
				WHERE objective_id = $1 AND status = 'running'`, obj.ID); err != nil {
				t.Fatal(err)
			}
			if tc.dead {
				if _, err := f.pool.Exec(ctx, `UPDATE aum_executions SET status = 'running', retryable = false, error = '',
					finished_at = NULL, lease_until = NOW() - interval '1 minute' WHERE idempotency_key = $1`,
					ExecKey(obj.ID, "build")); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := eng.ResumeOpen(ctx); err != nil || n < 1 {
				t.Fatalf("ResumeOpen = %d, %v", n, err)
			}
			o, tasks := f.status(t, eng, actor, obj.ID)
			if o.Status != ObjectiveSucceeded {
				t.Fatalf("objective %s after resuming; build %+v", o.Status, taskByRef(tasks, "build"))
			}
			if got := build.counts(); got != [3]int32{1, 2, 1} {
				t.Errorf("stages ran draft/images/publish %v, want 1/2/1: the first stage was repeated or one was skipped", got)
			}
			if build.imagesGot[1] != `{"page": "draft-1"}` {
				t.Errorf("the resumed images stage started from %s, not the draft's checkpoint", build.imagesGot[1])
			}
			b := taskByRef(tasks, "build")
			if b.Attempts != 2 || string(b.Output) != `{"published": true}` {
				t.Errorf("build = attempts %d, output %s", b.Attempts, b.Output)
			}
			if stage, _ := checkpointOf(t, f, obj.ID, "build"); stage != "publish" {
				t.Errorf("last checkpoint %q, want publish", stage)
			}
			if after.runs.Load() != 1 {
				t.Errorf("the next step ran %d times, want 1", after.runs.Load())
			}

			// A finished step never runs again, however often it is driven.
			if n, err := eng.ResumeOpen(ctx); err != nil || n != 0 {
				t.Errorf("ResumeOpen on a finished objective = %d, %v", n, err)
			}
			if err := eng.Drive(ctx, f.a.ws, obj.ID); err != nil {
				t.Fatal(err)
			}
			if got := build.counts(); got != [3]int32{1, 2, 1} {
				t.Errorf("a finished step ran again: %v", got)
			}
		})
	}
}

// A stage that fails for a while makes the step retry; the retry starts
// after the last saved stage.
func TestStepRetryStartsAfterItsLastCheckpoint(t *testing.T) {
	f := newFixture(t, "aum_step_checkpoint_retry")
	ctx := context.Background()
	build := &stagedTool{failImages: true}
	eng := f.engine(t, nil, build.tool("build"))
	actor := f.a.asMember()
	obj, _, _, err := eng.Submit(ctx, actor, "objective-checkpoint-retry", Plan{Title: "Build a page", Steps: []Step{
		{Ref: "build", Tool: "build"}}})
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	o, tasks := f.status(t, eng, actor, obj.ID)
	if o.Status != ObjectiveSucceeded || taskByRef(tasks, "build").Attempts != 2 {
		t.Fatalf("objective %s, build %+v", o.Status, taskByRef(tasks, "build"))
	}
	if got := build.counts(); got != [3]int32{1, 2, 1} {
		t.Errorf("stages ran draft/images/publish %v, want 1/2/1", got)
	}
	if n := f.count(t, `SELECT attempts FROM aum_executions WHERE idempotency_key = $1`, ExecKey(obj.ID, "build")); n != 2 {
		t.Errorf("the executor counted %d attempts, want 2", n)
	}
}

// A checkpoint belongs to its task, objective and business, and only the
// dispatch holding the task may write it.
func TestCheckpointIsScopedToItsTaskAndDispatch(t *testing.T) {
	f := newFixture(t, "aum_step_checkpoint_scope")
	ctx := context.Background()
	work := &sideEffect{}
	eng := f.engine(t, nil, work.tool("work", TierRead, true))
	store := NewPGObjectives(f.pool)
	plan := Plan{Title: "Two steps", MaxParallel: 1, Steps: []Step{{Ref: "one", Tool: "work"}, {Ref: "two", Tool: "work"}}}
	a := createOnly(t, eng, f.a.asMember(), "objective-scope-a", plan)
	b := createOnly(t, eng, f.b.asMember(), "objective-scope-b", plan)

	now := time.Now()
	claimed, err := store.Claim(ctx, f.a.ws, a.ID, now, now.Add(time.Minute))
	if err != nil || len(claimed.Tasks) != 1 {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	task := claimed.Tasks[0]
	_, aTasks := f.status(t, eng, f.a.asMember(), a.ID)
	pending := taskByRef(aTasks, "two")
	_, bTasks := f.status(t, eng, f.b.asMember(), b.ID)
	other := taskByRef(bTasks, "one")

	save := func(ws int, obj, id int64, attempt int, stage string) error {
		return store.SaveCheckpoint(ctx, ws, obj, id, attempt, Checkpoint{Stage: stage, Data: json.RawMessage(`{"n":1}`), SavedAt: now})
	}
	if err := save(f.a.ws, a.ID, task.ID, task.Attempts, "first"); err != nil {
		t.Fatal(err)
	}
	if c, ok, err := store.LoadCheckpoint(ctx, f.a.ws, a.ID, task.ID); err != nil || !ok || c.Stage != "first" || string(c.Data) != `{"n": 1}` {
		t.Fatalf("own checkpoint = %+v %v %v", c, ok, err)
	}

	// Another business, or another objective, reads nothing and writes
	// nothing, as for a task that does not exist.
	for name, read := range map[string][3]int64{
		"other business":           {int64(f.b.ws), a.ID, task.ID},
		"other business objective": {int64(f.b.ws), b.ID, task.ID},
		"other objective":          {int64(f.a.ws), b.ID, task.ID},
	} {
		if _, _, err := store.LoadCheckpoint(ctx, int(read[0]), read[1], read[2]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s read the checkpoint: %v", name, err)
		}
		if err := save(int(read[0]), read[1], read[2], task.Attempts, "stolen"); !errors.Is(err, ErrStale) {
			t.Errorf("%s wrote the checkpoint: %v", name, err)
		}
	}
	// A task that is not running, an older dispatch, and a task in another
	// business with nothing saved.
	if err := save(f.a.ws, a.ID, pending.ID, pending.Attempts, "early"); !errors.Is(err, ErrStale) {
		t.Errorf("a pending task took a checkpoint: %v", err)
	}
	if err := save(f.a.ws, a.ID, task.ID, task.Attempts-1, "stale"); !errors.Is(err, ErrStale) {
		t.Errorf("an older dispatch wrote the checkpoint: %v", err)
	}
	if _, ok, err := store.LoadCheckpoint(ctx, f.b.ws, b.ID, other.ID); err != nil || ok {
		t.Errorf("a task with nothing saved: ok %v, %v", ok, err)
	}
	if c, _, _ := store.LoadCheckpoint(ctx, f.a.ws, a.ID, task.ID); c.Stage != "first" {
		t.Errorf("the checkpoint changed to %q", c.Stage)
	}

	// Once the step is done, its checkpoint can no longer change.
	if err := store.Complete(ctx, f.a.ws, task.ID, task.Attempts, Outcome{Kind: OutcomeSucceeded, Output: json.RawMessage(`{}`), Verified: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := save(f.a.ws, a.ID, task.ID, task.Attempts, "late"); !errors.Is(err, ErrStale) {
		t.Errorf("a finished step took a checkpoint: %v", err)
	}
	if err := store.SaveCheckpoint(ctx, f.a.ws, a.ID, task.ID, task.Attempts, Checkpoint{Stage: "Bad"}); !errors.Is(err, ErrBadCheckpoint) {
		t.Errorf("a bad stage name: %v", err)
	}
}
