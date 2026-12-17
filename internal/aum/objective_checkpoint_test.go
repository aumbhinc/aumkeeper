package aum

// Step checkpoints without a database (#917): how RunStages starts after
// the last saved stage, what it refuses, and that nothing is saved outside
// an objective.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// memCheckpoints keeps one task's checkpoint and can refuse saves.
type memCheckpoints struct {
	saved   []Checkpoint
	last    *Checkpoint
	saveErr error
}

func (m *memCheckpoints) SaveCheckpoint(_ context.Context, _ int, _, _ int64, _ int, c Checkpoint) error {
	if m.saveErr != nil {
		return m.saveErr
	}
	m.saved = append(m.saved, c)
	m.last = &c
	return nil
}

func (m *memCheckpoints) LoadCheckpoint(context.Context, int, int64, int64) (Checkpoint, bool, error) {
	if m.last == nil {
		return Checkpoint{}, false, nil
	}
	return *m.last, true, nil
}

func withMem(m *memCheckpoints) context.Context {
	return context.WithValue(context.Background(), checkpointKey{}, &Checkpointer{
		store: m, workspaceID: 1, objectiveID: 2, taskID: 3, attempt: 1, now: time.Now,
	})
}

// threeStages appends each stage's name to ran and adds it to the state.
func threeStages(ran *[]string) []Stage {
	stage := func(name string) Stage {
		return Stage{Name: name, Run: func(_ context.Context, state json.RawMessage) (json.RawMessage, error) {
			*ran = append(*ran, name)
			var done []string
			if len(state) > 0 {
				if err := json.Unmarshal(state, &done); err != nil {
					return nil, err
				}
			}
			return json.Marshal(append(done, name))
		}}
	}
	return []Stage{stage("one"), stage("two"), stage("three")}
}

func TestRunStagesOutsideAnObjectiveRunsEverything(t *testing.T) {
	var ran []string
	out, err := RunStages(context.Background(), nil, threeStages(&ran)...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, ",") != "one,two,three" || string(out) != `["one","two","three"]` {
		t.Errorf("ran %v, out %s", ran, out)
	}
	if CheckpointerFrom(context.Background()) != nil {
		t.Error("a Checkpointer outside an objective")
	}
	var none *Checkpointer
	if err := none.Save(context.Background(), "one", nil); err != nil {
		t.Errorf("a nil Checkpointer refused a save: %v", err)
	}
}

func TestRunStagesSavesEachStageAndStartsAfterTheLast(t *testing.T) {
	m := &memCheckpoints{}
	var ran []string
	if _, err := RunStages(withMem(m), nil, threeStages(&ran)...); err != nil {
		t.Fatal(err)
	}
	if len(m.saved) != 3 || m.saved[1].Stage != "two" || string(m.saved[1].Data) != `["one","two"]` {
		t.Fatalf("saved %+v", m.saved)
	}

	// Saved after "two": only "three" runs, from what "two" left.
	m = &memCheckpoints{last: &Checkpoint{Stage: "two", Data: json.RawMessage(`["one","two"]`)}}
	ran = nil
	out, err := RunStages(withMem(m), json.RawMessage(`["ignored"]`), threeStages(&ran)...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, ",") != "three" || string(out) != `["one","two","three"]` {
		t.Errorf("ran %v, out %s", ran, out)
	}

	// Everything was saved: nothing runs again, and the last state is the
	// answer.
	ran = nil
	out, err = RunStages(withMem(m), nil, threeStages(&ran)...)
	if err != nil || len(ran) != 0 || string(out) != `["one","two","three"]` {
		t.Errorf("after the last stage: ran %v, out %s, %v", ran, out, err)
	}
}

func TestRunStagesStopsWhenItCannotSaveOrDoesNotMatch(t *testing.T) {
	m := &memCheckpoints{saveErr: ErrStale}
	var ran []string
	if _, err := RunStages(withMem(m), nil, threeStages(&ran)...); !errors.Is(err, ErrStale) || len(ran) != 1 {
		t.Errorf("a dispatch that lost the step went on: ran %v, %v", ran, err)
	}

	m = &memCheckpoints{last: &Checkpoint{Stage: "renamed"}}
	ran = nil
	var f *Failure
	if _, err := RunStages(withMem(m), nil, threeStages(&ran)...); !errors.As(err, &f) || f.Retryable || len(ran) != 0 {
		t.Errorf("an unknown saved stage: ran %v, %v", ran, err)
	}

	noop := func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil }
	for _, stages := range [][]Stage{
		{{Name: "Bad name", Run: noop}},
		{{Name: "a", Run: noop}, {Name: "a", Run: noop}},
		{{Name: "a"}},
	} {
		if _, err := RunStages(context.Background(), nil, stages...); !errors.Is(err, ErrBadCheckpoint) {
			t.Errorf("stages %+v: %v", stages, err)
		}
	}
}

func TestCheckpointSaveRefusesBadValues(t *testing.T) {
	ctx := withMem(&memCheckpoints{})
	cp := CheckpointerFrom(ctx)
	for name, c := range map[string]struct {
		stage string
		data  json.RawMessage
	}{
		"empty stage":   {"", nil},
		"upper case":    {"Stage", nil},
		"long stage":    {strings.Repeat("a", 65), nil},
		"not JSON":      {"a", json.RawMessage(`{`)},
		"too much data": {"a", json.RawMessage(`"` + strings.Repeat("x", MaxInput) + `"`)},
	} {
		if err := cp.Save(ctx, c.stage, c.data); !errors.Is(err, ErrBadCheckpoint) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An engine whose store keeps no checkpoints gives tools none.
func TestEngineWithoutCheckpointStore(t *testing.T) {
	e := &Engine{Store: newMemStore()}
	if CheckpointerFrom(e.withCheckpoints(context.Background(), 1, Task{ID: 1})) != nil {
		t.Error("a Checkpointer from a store that keeps none")
	}
}
