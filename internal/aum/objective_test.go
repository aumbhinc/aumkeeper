package aum

// The objective engine against an in-memory store and a stand-in executor:
// ordering, parallelism, retries, approvals, interruption and resumption,
// cancellation, and who may see or change what (#641). The same engine runs
// on Postgres through the real executor in objective_db_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// ---- in-memory store ----

type memStore struct {
	mu     sync.Mutex
	next   int64
	objs   map[int64]*Objective
	tasks  map[int64][]*Task
	events map[int64][]Event
	keys   map[string]int64
	// dropComplete makes the next n Complete calls vanish, as if the
	// process died after the tool ran and before the outcome was stored.
	dropComplete int
}

func newMemStore() *memStore {
	return &memStore{objs: map[int64]*Objective{}, tasks: map[int64][]*Task{}, events: map[int64][]Event{}, keys: map[string]int64{}}
}

func (m *memStore) ev(id int64, actor int, ref, kind, detail string) {
	m.events[id] = append(m.events[id], Event{ID: int64(len(m.events[id]) + 1), ActorID: actor, TaskRef: ref, Event: kind, Detail: detail})
}

func (m *memStore) obj(ws int, id int64) (*Objective, error) {
	o := m.objs[id]
	if o == nil || o.WorkspaceID != ws {
		return nil, ErrNotFound
	}
	return o, nil
}

func copyTasks(ts []*Task) []Task {
	out := make([]Task, len(ts))
	for i, t := range ts {
		out[i] = *t
	}
	return out
}

func (m *memStore) Create(_ context.Context, ws, actor int, key string, p Plan, hash string, now time.Time) (Objective, []Task, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := fmt.Sprintf("%d/%s", ws, key)
	if id, ok := m.keys[k]; ok {
		o := m.objs[id]
		if o.RequestedBy != actor || o.PlanHash != hash {
			return Objective{}, nil, false, ErrKeyReused
		}
		return *o, copyTasks(m.tasks[id]), false, nil
	}
	m.next++
	o := &Objective{ID: m.next, WorkspaceID: ws, RequestedBy: actor, Key: key, PlanHash: hash, Title: p.Title,
		Status: ObjectiveRunning, MaxParallel: p.MaxParallel, CreatedAt: now}
	m.objs[o.ID], m.keys[k] = o, o.ID
	for i, s := range p.Steps {
		m.tasks[o.ID] = append(m.tasks[o.ID], &Task{ID: o.ID*1000 + int64(i), ObjectiveID: o.ID, Seq: i, Ref: s.Ref, Tool: s.Tool,
			Input: s.Input, Deps: s.After, Status: TaskPending, MaxAttempts: s.MaxAttempts, NotBefore: now})
	}
	m.ev(o.ID, actor, "", "created", "")
	return *o, copyTasks(m.tasks[o.ID]), true, nil
}

func (m *memStore) KeyUsed(_ context.Context, ws int, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.keys[fmt.Sprintf("%d/%s", ws, key)]
	return ok, nil
}

func (m *memStore) Get(_ context.Context, ws int, id int64) (Objective, []Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, err := m.obj(ws, id)
	if err != nil {
		return Objective{}, nil, err
	}
	return *o, copyTasks(m.tasks[id]), nil
}

func (m *memStore) Events(_ context.Context, ws int, id int64) ([]Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.obj(ws, id); err != nil {
		return nil, err
	}
	return slices.Clone(m.events[id]), nil
}

func (m *memStore) byRef(id int64, ref string) *Task {
	for _, t := range m.tasks[id] {
		if t.Ref == ref {
			return t
		}
	}
	return nil
}

func (m *memStore) depsDone(t *Task) bool {
	for _, d := range t.Deps {
		if m.byRef(t.ObjectiveID, d).Status != TaskSucceeded {
			return false
		}
	}
	return true
}

func (m *memStore) depsDead(t *Task) bool {
	for _, d := range t.Deps {
		switch m.byRef(t.ObjectiveID, d).Status {
		case TaskFailed, TaskSkipped, TaskCancelled:
			return true
		}
	}
	return false
}

func (m *memStore) Claim(_ context.Context, ws int, id int64, now, lease time.Time) (Claimed, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, err := m.obj(ws, id)
	if err != nil {
		return Claimed{}, err
	}
	if o.Status != ObjectiveRunning {
		return Claimed{}, nil
	}
	ts := m.tasks[id]
	for _, t := range ts {
		if t.Status == TaskRunning && t.LeaseUntil != nil && t.LeaseUntil.Before(now) {
			t.Status, t.LeaseUntil = TaskPending, nil
			m.ev(id, 0, t.Ref, "recovered", "")
		}
	}
	for changed := true; changed; {
		changed = false
		for _, t := range ts {
			if t.Status == TaskPending && m.depsDead(t) {
				t.Status, t.Error = TaskSkipped, stepFailedMessage
				m.ev(id, 0, t.Ref, "skipped", "")
				changed = true
			}
		}
	}
	for _, t := range ts {
		if t.Status == TaskPending && t.Tool == "" && m.depsDone(t) {
			t.Status = TaskAwaitingApproval
			m.ev(id, 0, t.Ref, "awaiting_approval", "")
		}
	}
	running := 0
	for _, t := range ts {
		if t.Status == TaskRunning {
			running++
		}
	}
	var c Claimed
	for _, t := range ts {
		if running >= o.MaxParallel {
			break
		}
		if t.Status == TaskPending && t.Tool != "" && !t.NotBefore.After(now) && m.depsDone(t) {
			l := lease
			t.Status, t.Attempts, t.LeaseUntil = TaskRunning, t.Attempts+1, &l
			running++
			c.Tasks = append(c.Tasks, *t)
			m.ev(id, 0, t.Ref, "dispatched", fmt.Sprintf("attempt %d", t.Attempts))
		}
	}
	if len(c.Tasks) > 0 {
		c.Outputs = map[string]json.RawMessage{}
		for _, t := range ts {
			if t.Status == TaskSucceeded && t.Output != nil {
				c.Outputs[t.Ref] = t.Output
			}
		}
	}
	for _, t := range ts {
		if t.Status == TaskPending && t.Tool != "" && t.NotBefore.After(now) && m.depsDone(t) {
			if c.NextAt == nil || t.NotBefore.Before(*c.NextAt) {
				nb := t.NotBefore
				c.NextAt = &nb
			}
		}
	}
	return c, nil
}

func (m *memStore) Complete(_ context.Context, ws int, taskID int64, attempt int, o Outcome, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dropComplete > 0 {
		m.dropComplete--
		return nil
	}
	id := taskID / 1000
	if _, err := m.obj(ws, id); err != nil {
		return err
	}
	var t *Task
	for _, x := range m.tasks[id] {
		if x.ID == taskID {
			t = x
		}
	}
	if t == nil {
		return ErrNotFound
	}
	if t.Status != TaskRunning || t.Attempts != attempt {
		m.ev(id, 0, t.Ref, "late_result", string(o.Kind))
		return ErrStale
	}
	t.LeaseUntil = nil
	switch o.Kind {
	case OutcomeSucceeded:
		t.Status, t.Output, t.Verified = TaskSucceeded, o.Output, o.Verified
	case OutcomeRetry:
		t.Status, t.NotBefore, t.Error = TaskPending, o.NotBefore, o.Error
	case OutcomeFailed:
		t.Status, t.Error = TaskFailed, o.Error
	case OutcomeCancelled:
		t.Status = TaskCancelled
	case OutcomeRelease:
		t.Status, t.NotBefore, t.Attempts = TaskPending, o.NotBefore, t.Attempts-1
	}
	m.ev(id, 0, t.Ref, string(o.Kind), o.Error)
	return nil
}

func (m *memStore) Approve(_ context.Context, ws, actor int, id int64, ref string, approve bool, now time.Time) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, err := m.obj(ws, id)
	if err != nil {
		return Task{}, err
	}
	t := m.byRef(id, ref)
	if t == nil || t.Tool != "" {
		return Task{}, ErrNotFound
	}
	if t.Status != TaskAwaitingApproval || o.Status != ObjectiveRunning {
		if (approve && t.Status == TaskSucceeded) || (!approve && t.Status == TaskFailed) {
			return *t, nil
		}
		return Task{}, ErrNotAwaiting
	}
	o.Interventions++
	if approve {
		t.Status, t.Verified = TaskSucceeded, true
		m.ev(id, actor, ref, "approved", "")
	} else {
		t.Status, t.Error = TaskFailed, "A person did not approve this step."
		m.ev(id, actor, ref, "rejected", "")
	}
	return *t, nil
}

func (m *memStore) Cancel(_ context.Context, ws, actor int, id int64, now time.Time) (Objective, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, err := m.obj(ws, id)
	if err != nil {
		return Objective{}, nil, err
	}
	if o.Status != ObjectiveRunning && o.Status != ObjectivePaused {
		return *o, nil, nil
	}
	var keys []string
	for _, t := range m.tasks[id] {
		switch t.Status {
		case TaskRunning:
			keys = append(keys, ExecKey(id, t.Ref))
			fallthrough
		case TaskPending, TaskAwaitingApproval:
			t.Status, t.LeaseUntil = TaskCancelled, nil
		}
	}
	o.Status, o.Interventions = ObjectiveCancelled, o.Interventions+1
	m.ev(id, actor, "", "cancelled", "")
	return *o, keys, nil
}

func (m *memStore) Settle(_ context.Context, ws int, id int64, now time.Time) (Objective, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, err := m.obj(ws, id)
	if err != nil {
		return Objective{}, err
	}
	if o.Status != ObjectiveRunning {
		return *o, nil
	}
	bad := 0
	for _, t := range m.tasks[id] {
		switch t.Status {
		case TaskPending, TaskRunning, TaskAwaitingApproval:
			return *o, nil
		case TaskSucceeded:
		default:
			bad++
		}
	}
	o.Status, o.FinishedAt = ObjectiveSucceeded, &now
	if bad > 0 {
		o.Status = ObjectiveFailed
	}
	m.ev(id, 0, "", "objective_"+o.Status, "")
	return *o, nil
}

func (m *memStore) Open(_ context.Context, now time.Time, limit int) ([]OpenRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OpenRef
	for id := int64(1); id <= m.next; id++ {
		o := m.objs[id]
		if o.Status != ObjectiveRunning {
			continue
		}
		open, due := false, false
		for _, t := range m.tasks[id] {
			switch {
			case t.Status == TaskRunning && t.LeaseUntil != nil && t.LeaseUntil.Before(now):
				due = true
			case t.Status == TaskPending && !t.NotBefore.After(now) && (m.depsDone(t) || m.depsDead(t)):
				due = true
			}
			if t.Status == TaskPending || t.Status == TaskRunning || t.Status == TaskAwaitingApproval {
				open = true
			}
		}
		if due || !open {
			out = append(out, OpenRef{WorkspaceID: o.WorkspaceID, ID: id})
		}
	}
	return out, nil
}

func (m *memStore) Stats(context.Context, int) (Stats, error) { return Stats{}, nil }

func (m *memStore) List(_ context.Context, ws int, f ListFilter) ([]Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Session
	for id := m.next; id > 0; id-- {
		o := m.objs[id]
		if o == nil || o.WorkspaceID != ws || (f.RequestedBy != 0 && o.RequestedBy != f.RequestedBy) ||
			(f.Before != 0 && id >= f.Before) || !strings.Contains(strings.ToLower(o.Title), strings.ToLower(f.Query)) {
			continue
		}
		row := Session{Objective: *o, StepsTotal: len(m.tasks[id])}
		for _, t := range m.tasks[id] {
			if t.Status == TaskSucceeded {
				row.StepsDone++
			}
			if t.Status == TaskAwaitingApproval && o.Status == ObjectiveRunning {
				row.Blocked = true
			}
		}
		switch {
		case f.Status == "":
		case f.Status == SessionBlocked && !row.Blocked,
			f.Status == ObjectiveRunning && (o.Status != ObjectiveRunning || row.Blocked),
			f.Status != SessionBlocked && f.Status != ObjectiveRunning && o.Status != f.Status:
			continue
		}
		out = append(out, row)
		if len(out) == f.Limit {
			break
		}
	}
	return out, nil
}

func (m *memStore) status(t *testing.T, id int64, ref string) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	task := m.byRef(id, ref)
	if task == nil {
		t.Fatalf("no task %s", ref)
	}
	return task.Status
}

func (m *memStore) eventKinds(id int64, ref string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, e := range m.events[id] {
		if ref == "" || e.TaskRef == ref {
			out = append(out, e.Event)
		}
	}
	return out
}

// ---- stand-in executor ----

// behavior is what a test tool does. attempt counts runs of this key.
type behavior func(ctx context.Context, attempt int, input json.RawMessage) (json.RawMessage, error)

// fakeRunner keeps what the real executor keeps for the engine's purposes:
// a result per key, replayed instead of run again, except a retryable
// failure, which runs again.
type fakeRunner struct {
	mu        sync.Mutex
	tools     map[string]behavior
	results   map[string]Result
	runs      map[string]int // times the tool really ran, per key
	inputs    map[string]json.RawMessage
	cancelled []string
	denied    bool
	// force replaces the status of a tool's result, to stand in for one the
	// engine does not know.
	force     map[string]string
	live, max int
	actors    []Actor
}

func newRunner() *fakeRunner {
	return &fakeRunner{tools: map[string]behavior{}, results: map[string]Result{}, runs: map[string]int{}, inputs: map[string]json.RawMessage{}}
}

func (r *fakeRunner) Execute(ctx context.Context, actor Actor, name, key string, input json.RawMessage) (Result, error) {
	r.mu.Lock()
	r.actors = append(r.actors, actor)
	if r.denied {
		r.mu.Unlock()
		return Result{}, ErrDenied
	}
	if prev, ok := r.results[key]; ok && !(prev.Status == StatusFailed && prev.Retryable) {
		r.mu.Unlock()
		prev.Replayed = true
		return prev, nil
	}
	b := r.tools[name]
	r.runs[key]++
	attempt := r.runs[key]
	r.inputs[key] = input
	r.live++
	r.max = max(r.max, r.live)
	r.mu.Unlock()

	out, err := b(ctx, attempt, input)

	r.mu.Lock()
	defer r.mu.Unlock()
	r.live--
	res := Result{Tool: name, Attempts: attempt}
	var fail *Failure
	switch {
	case err == nil:
		res.Status, res.Output, res.Verified = StatusSucceeded, out, true
	case errors.As(err, &fail):
		res.Status, res.Error, res.Retryable = StatusFailed, fail.Message, fail.Retryable
	default:
		res.Status, res.Error, res.Retryable = StatusFailed, msgInternal, true
	}
	if f := r.force[name]; f != "" {
		res.Status = f
	}
	r.results[key] = res
	return res, nil
}

func (r *fakeRunner) Cancel(_ context.Context, _ Actor, key string) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelled = append(r.cancelled, key)
	return Result{}, nil
}

func (r *fakeRunner) ran(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[key]
}

type roles map[[2]int]string

func (r roles) MemberRole(_ context.Context, ws, user int) (string, error) {
	return r[[2]int{ws, user}], nil
}

type clock struct {
	mu sync.Mutex
	t  time.Time
	// slept records every wait the engine asked for.
	slept []time.Duration
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

const (
	wsA, wsB                  = 1, 2
	ownerA, memberA, memberA2 = 10, 11, 12
	ownerB                    = 20
)

type rig struct {
	store  *memStore
	runner *fakeRunner
	clock  *clock
	plans  *fakePlans
	eng    *Engine
}

// fakePlans is the plan check: every workspace has Aum unless it is listed
// in off, and err makes the check itself fail.
type fakePlans struct {
	mu     sync.Mutex
	off    map[int]bool
	err    error
	checks int
}

func (p *fakePlans) AllowsAum(_ context.Context, ws int) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks++
	if p.err != nil {
		return false, p.err
	}
	return !p.off[ws], nil
}

func (p *fakePlans) set(ws int, on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.off[ws] = !on
}

func newRig(t *testing.T, names ...string) *rig {
	t.Helper()
	var tools []Tool
	for _, n := range names {
		tools = append(tools, Tool{
			Name: n, Tier: TierRead, Rerunnable: true,
			Authorize: func(context.Context, Actor) error { return nil },
			Run: func(context.Context, Actor, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{}`), nil
			},
		})
	}
	reg, err := NewRegistry(tools...)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{store: newMemStore(), runner: newRunner(), clock: &clock{t: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)},
		plans: &fakePlans{off: map[int]bool{}}}
	for _, n := range names {
		r.runner.tools[n] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		}
	}
	r.eng = &Engine{
		Runner: r.runner, Tools: reg, Store: r.store, Now: r.clock.Now, Sleep: r.clock.Sleep, Plans: r.plans,
		Roles: roles{{wsA, ownerA}: domain.RoleOwner, {wsA, memberA}: domain.RoleMember, {wsA, memberA2}: domain.RoleMember,
			{wsB, ownerB}: domain.RoleOwner},
	}
	return r
}

func (r *rig) as(ws, user int) Actor { return Actor{WorkspaceID: ws, UserID: user} }

func (r *rig) submit(t *testing.T, actor Actor, key string, p Plan) Objective {
	t.Helper()
	o, _, _, err := r.eng.Submit(context.Background(), actor, key, p)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	r.eng.Wait()
	o, _, err = r.eng.Status(context.Background(), actor, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// create stores a plan without starting it, so a test can drive it by hand.
func (r *rig) create(ctx context.Context, actor Actor, key string, p Plan) (Objective, []Task, bool, error) {
	p, err := p.Normalize(r.eng.Tools)
	if err != nil {
		return Objective{}, nil, false, err
	}
	return r.store.Create(ctx, actor.WorkspaceID, actor.UserID, key, p, p.Hash(), r.clock.Now())
}

func step(ref, tool string, after ...string) Step {
	return Step{Ref: ref, Tool: tool, After: after}
}

// ---- tests ----

func TestPlanNormalize(t *testing.T) {
	r := newRig(t, "read", "make")
	cases := map[string]Plan{
		"no title":         {Steps: []Step{step("a", "read")}},
		"no steps":         {Title: "x"},
		"bad ref":          {Title: "x", Steps: []Step{step("A b", "read")}},
		"duplicate ref":    {Title: "x", Steps: []Step{step("a", "read"), step("a", "read")}},
		"unknown tool":     {Title: "x", Steps: []Step{step("a", "nope")}},
		"unknown dep":      {Title: "x", Steps: []Step{step("a", "read", "zz")}},
		"self wait":        {Title: "x", Steps: []Step{step("a", "read", "a")}},
		"cycle":            {Title: "x", Steps: []Step{step("a", "read", "b"), step("b", "read", "a")}},
		"too parallel":     {Title: "x", MaxParallel: 99, Steps: []Step{step("a", "read")}},
		"tool and gate":    {Title: "x", Steps: []Step{{Ref: "a", Tool: "read", Approval: true}}},
		"neither":          {Title: "x", Steps: []Step{{Ref: "a"}}},
		"input not object": {Title: "x", Steps: []Step{{Ref: "a", Tool: "read", Input: json.RawMessage(`[1]`)}}},
		"uses undeclared result": {Title: "x", Steps: []Step{step("a", "make"),
			{Ref: "b", Tool: "read", Input: json.RawMessage(`{"n":{"from":"a","path":"id"}}`)}}},
	}
	for name, p := range cases {
		_, err := p.Normalize(r.eng.Tools)
		var pe *PlanError
		if !errors.As(err, &pe) {
			t.Errorf("%s: got %v, want a PlanError", name, err)
		}
	}
	ok, err := Plan{Title: " Restock ", Steps: []Step{step("a", "read"), step("b", "read", "a", "a")}}.Normalize(r.eng.Tools)
	if err != nil {
		t.Fatal(err)
	}
	if ok.Title != "Restock" || ok.MaxParallel != DefaultParallel || ok.Steps[1].MaxAttempts != DefaultAttempts ||
		len(ok.Steps[1].After) != 1 || string(ok.Steps[0].Input) != `{}` {
		t.Errorf("defaults not applied: %+v", ok)
	}
}

func TestOrderParallelismAndResultsBetweenSteps(t *testing.T) {
	r := newRig(t, "make", "use", "work", "finish")
	r.runner.tools["make"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"draft":{"id":7,"lines":[{"qty":3}]}}`), nil
	}
	r.runner.tools["use"] = func(_ context.Context, _ int, in json.RawMessage) (json.RawMessage, error) {
		return in, nil
	}
	work := func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		time.Sleep(30 * time.Millisecond)
		return json.RawMessage(`{}`), nil
	}
	r.runner.tools["work"] = work
	var mu sync.Mutex
	var order []string
	for _, n := range []string{"make", "use", "work", "finish"} {
		inner := r.runner.tools[n]
		name := n
		r.runner.tools[n] = func(ctx context.Context, a int, in json.RawMessage) (json.RawMessage, error) {
			mu.Lock()
			order = append(order, name+"+")
			mu.Unlock()
			out, err := inner(ctx, a, in)
			mu.Lock()
			order = append(order, name+"-")
			mu.Unlock()
			return out, err
		}
	}
	obj := r.submit(t, r.as(wsA, memberA), "objective-0001", Plan{Title: "Order", MaxParallel: 2, Steps: []Step{
		step("first", "make"),
		{Ref: "second", Tool: "use", After: []string{"first"}, Input: json.RawMessage(`{"draft_id":{"from":"first","path":"draft.id"},"qty":{"from":"first","path":"draft.lines.0.qty"},"note":"x"}`)},
		step("w1", "work", "first"), step("w2", "work", "first"), step("w3", "work", "first"),
		step("last", "finish", "second", "w1", "w2", "w3"),
	}})
	if obj.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s, want succeeded; events %v", obj.Status, r.store.eventKinds(obj.ID, ""))
	}
	got := string(r.runner.inputs[ExecKey(obj.ID, "second")])
	if got != `{"draft_id":7,"note":"x","qty":3}` {
		t.Errorf("second step's input = %s", got)
	}
	pos := func(e string) int { return slices.Index(order, e) }
	for _, dep := range []string{"second", "w1", "w2", "w3"} {
		if pos(dep+"-") > pos("last+") {
			t.Errorf("last started before %s finished: %v", dep, order)
		}
	}
	if pos("first-") > pos("second+") || pos("first-") > pos("w1+") {
		t.Errorf("a step started before its dependency finished: %v", order)
	}
	if r.runner.max > 2 {
		t.Errorf("%d steps ran at once, limit 2", r.runner.max)
	}
	if r.runner.max < 2 {
		t.Errorf("independent steps never ran together")
	}
}

func TestRetryWithBackoffThenGiveUp(t *testing.T) {
	r := newRig(t, "flaky", "after", "never")
	r.runner.tools["flaky"] = func(_ context.Context, attempt int, _ json.RawMessage) (json.RawMessage, error) {
		if attempt < 3 {
			return nil, &Failure{Message: "The supplier is busy.", Retryable: true}
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	r.runner.tools["never"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		return nil, &Failure{Message: "Still busy.", Retryable: true}
	}
	good := r.submit(t, r.as(wsA, memberA), "objective-0002", Plan{Title: "Retry", Steps: []Step{step("a", "flaky"), step("b", "after", "a")}})
	if good.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s", good.Status)
	}
	if n := r.runner.ran(ExecKey(good.ID, "a")); n != 3 {
		t.Errorf("tool ran %d times, want 3", n)
	}
	if want := []time.Duration{2 * time.Second, 4 * time.Second}; !slices.Equal(r.clock.slept, want) {
		t.Errorf("waited %v, want %v", r.clock.slept, want)
	}

	bad := r.submit(t, r.as(wsA, memberA), "objective-0003", Plan{Title: "Give up", Steps: []Step{
		{Ref: "a", Tool: "never", MaxAttempts: 2}, step("b", "after", "a")}})
	if bad.Status != ObjectiveFailed {
		t.Fatalf("objective %s, want failed", bad.Status)
	}
	if n := r.runner.ran(ExecKey(bad.ID, "a")); n != 2 {
		t.Errorf("tool ran %d times, want 2", n)
	}
	if s := r.store.status(t, bad.ID, "b"); s != TaskSkipped {
		t.Errorf("dependent is %s, want skipped", s)
	}
	if n := r.runner.ran(ExecKey(bad.ID, "b")); n != 0 {
		t.Errorf("a step behind a failed one ran %d times", n)
	}
}

func TestApprovalWaitsForAPerson(t *testing.T) {
	r := newRig(t, "draft", "report")
	plan := Plan{Title: "Sale", Steps: []Step{step("draft", "draft"), {Ref: "ok", Approval: true, After: []string{"draft"}}, step("report", "report", "ok")}}
	obj := r.submit(t, r.as(wsA, memberA), "objective-0004", plan)
	if obj.Status != ObjectiveRunning || r.store.status(t, obj.ID, "ok") != TaskAwaitingApproval {
		t.Fatalf("objective %s, gate %s", obj.Status, r.store.status(t, obj.ID, "ok"))
	}
	if r.runner.ran(ExecKey(obj.ID, "report")) != 0 {
		t.Fatal("a step past an approval ran before approval")
	}
	// Nothing to do while a person has not answered.
	if refs, _ := r.store.Open(context.Background(), r.clock.Now().Add(time.Hour), 10); len(refs) != 0 {
		t.Errorf("an objective waiting for a person is reported open: %v", refs)
	}
	// Another member of the business may not decide for them.
	if _, err := r.eng.Decide(context.Background(), r.as(wsA, memberA2), obj.ID, "ok", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("another member decided: %v", err)
	}
	// Another business sees nothing.
	if _, err := r.eng.Decide(context.Background(), r.as(wsB, ownerB), obj.ID, "ok", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business decided: %v", err)
	}
	if _, err := r.eng.Decide(context.Background(), r.as(wsA, ownerA), obj.ID, "ok", true); err != nil {
		t.Fatal(err)
	}
	r.eng.Wait()
	o, _, _ := r.eng.Status(context.Background(), r.as(wsA, ownerA), obj.ID)
	if o.Status != ObjectiveSucceeded || o.Interventions != 1 {
		t.Errorf("objective %s with %d interventions", o.Status, o.Interventions)
	}
	// Approving twice changes nothing.
	if _, err := r.eng.Decide(context.Background(), r.as(wsA, ownerA), obj.ID, "ok", true); err != nil {
		t.Errorf("repeated approval: %v", err)
	}
	r.eng.Wait()
	if n := r.runner.ran(ExecKey(obj.ID, "report")); n != 1 {
		t.Errorf("report ran %d times", n)
	}

	rej := r.submit(t, r.as(wsA, memberA), "objective-0005", plan)
	if _, err := r.eng.Decide(context.Background(), r.as(wsA, memberA), rej.ID, "ok", false); err != nil {
		t.Fatal(err)
	}
	r.eng.Wait()
	o, _, _ = r.eng.Status(context.Background(), r.as(wsA, memberA), rej.ID)
	if o.Status != ObjectiveFailed || r.store.status(t, rej.ID, "report") != TaskSkipped {
		t.Errorf("rejected objective is %s, report %s", o.Status, r.store.status(t, rej.ID, "report"))
	}
}

func TestInterruptedObjectiveResumesWithoutRepeatingSideEffects(t *testing.T) {
	r := newRig(t, "create", "ship", "tell")
	var shipped sync.WaitGroup
	shipped.Add(1)
	r.runner.tools["create"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"id":1}`), nil
	}
	// ship blocks until the process is stopped, as a worker cut off midway.
	r.runner.tools["ship"] = func(ctx context.Context, attempt int, _ json.RawMessage) (json.RawMessage, error) {
		if attempt == 1 {
			shipped.Done()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return json.RawMessage(`{"shipped":true}`), nil
	}
	r.runner.tools["tell"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"told":true}`), nil
	}
	actor := r.as(wsA, memberA)
	plan := Plan{Title: "Ship", Steps: []Step{step("create", "create"), step("ship", "ship", "create"), step("tell", "tell", "ship")}}
	obj, _, _, err := r.create(context.Background(), actor, "objective-0006", plan)
	if err != nil {
		t.Fatal(err)
	}

	// First process: runs create, starts ship, is stopped.
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.eng.Drive(ctx, wsA, obj.ID) }()
	shipped.Wait()
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Drive returned %v", err)
	}
	if got := r.store.status(t, obj.ID, "create"); got != TaskSucceeded {
		t.Errorf("create is %s after the interruption", got)
	}
	if got := r.store.status(t, obj.ID, "ship"); got != TaskRunning {
		t.Errorf("the interrupted step is %s, want running until its lease ends", got)
	}
	if o, _, _ := r.eng.Status(context.Background(), actor, obj.ID); o.Status != ObjectiveRunning {
		t.Errorf("objective is %s", o.Status)
	}

	// Before the lease ends another worker leaves it alone.
	if refs, _ := r.store.Open(context.Background(), r.clock.Now(), 10); len(refs) != 0 {
		t.Errorf("a step still leased is reported open: %v", refs)
	}
	// After a restart, once the lease has ended, the objective is picked up.
	r.clock.Advance(r.eng.lease() + time.Second)
	n, err := r.eng.ResumeOpen(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("ResumeOpen = %d, %v", n, err)
	}
	o, _, _ := r.eng.Status(context.Background(), actor, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s after resuming; events %v", o.Status, r.store.eventKinds(obj.ID, ""))
	}
	if got := r.runner.ran(ExecKey(obj.ID, "create")); got != 1 {
		t.Errorf("create ran %d times; a finished step must not run again", got)
	}
	if got := r.runner.ran(ExecKey(obj.ID, "tell")); got != 1 {
		t.Errorf("tell ran %d times", got)
	}
	if !slices.Contains(r.store.eventKinds(obj.ID, "ship"), "recovered") {
		t.Errorf("the audit trail does not show the recovery: %v", r.store.eventKinds(obj.ID, "ship"))
	}
}

func TestCrashAfterToolRanBeforeOutcomeStored(t *testing.T) {
	r := newRig(t, "pay", "tell")
	r.store.dropComplete = 1 // the first outcome is lost
	actor := r.as(wsA, memberA)
	plan := Plan{Title: "Pay", Steps: []Step{step("pay", "pay"), step("tell", "tell", "pay")}}
	obj, _, _, err := r.create(context.Background(), actor, "objective-0007", plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Drive(context.Background(), wsA, obj.ID); err != nil {
		t.Fatal(err)
	}
	if r.store.status(t, obj.ID, "pay") != TaskRunning {
		t.Fatalf("pay is %s, want running (outcome lost)", r.store.status(t, obj.ID, "pay"))
	}
	r.clock.Advance(r.eng.lease() + time.Second)
	if _, err := r.eng.ResumeOpen(context.Background()); err != nil {
		t.Fatal(err)
	}
	o, _, _ := r.eng.Status(context.Background(), actor, obj.ID)
	if o.Status != ObjectiveSucceeded {
		t.Fatalf("objective %s", o.Status)
	}
	if got := r.runner.ran(ExecKey(obj.ID, "pay")); got != 1 {
		t.Errorf("the side effect happened %d times, want exactly once", got)
	}
}

func TestCancelStopsEverythingAndLateResultIsIgnored(t *testing.T) {
	r := newRig(t, "slow", "next")
	release := make(chan struct{})
	started := make(chan struct{})
	r.runner.tools["slow"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		close(started)
		<-release
		return json.RawMessage(`{}`), nil
	}
	actor := r.as(wsA, memberA)
	obj, _, _, err := r.create(context.Background(), actor, "objective-0008",
		Plan{Title: "Slow", Steps: []Step{step("slow", "slow"), step("next", "next", "slow")}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.eng.Drive(context.Background(), wsA, obj.ID) }()
	<-started

	// Another business cannot cancel it.
	if _, _, err := r.eng.Cancel(context.Background(), r.as(wsB, ownerB), obj.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancel from another business: %v", err)
	}
	if _, _, err := r.eng.Cancel(context.Background(), actor, obj.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	o, tasks, _ := r.eng.Status(context.Background(), actor, obj.ID)
	if o.Status != ObjectiveCancelled {
		t.Errorf("objective %s", o.Status)
	}
	for _, tk := range tasks {
		if tk.Status != TaskCancelled {
			t.Errorf("task %s is %s", tk.Ref, tk.Status)
		}
	}
	if r.runner.ran(ExecKey(obj.ID, "next")) != 0 {
		t.Error("a step ran after the objective was cancelled")
	}
	if !slices.Contains(r.runner.cancelled, ExecKey(obj.ID, "slow")) {
		t.Errorf("the running step was not asked to stop: %v", r.runner.cancelled)
	}
	if !slices.Contains(r.store.eventKinds(obj.ID, "slow"), "late_result") {
		t.Errorf("the late result was not logged: %v", r.store.eventKinds(obj.ID, "slow"))
	}
	if o.Interventions != 1 {
		t.Errorf("interventions = %d", o.Interventions)
	}
}

func TestWhoMaySeeAndSubmit(t *testing.T) {
	r := newRig(t, "read")
	ctx := context.Background()
	mine := r.submit(t, r.as(wsA, memberA), "objective-0009", Plan{Title: "Mine", Steps: []Step{step("a", "read")}})

	if _, _, err := r.eng.Status(ctx, r.as(wsA, memberA2), mine.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another member sees it: %v", err)
	}
	if _, _, err := r.eng.Status(ctx, r.as(wsB, ownerB), mine.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business sees it: %v", err)
	}
	if _, err := r.eng.Trail(ctx, r.as(wsB, ownerB), mine.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another business reads its trail: %v", err)
	}
	if _, _, err := r.eng.Status(ctx, r.as(wsA, ownerA), mine.ID); err != nil {
		t.Errorf("the owner cannot see it: %v", err)
	}
	// Not a member of the business, even with a session that names it.
	if _, _, _, err := r.eng.Submit(ctx, r.as(wsA, ownerB), "objective-0010", Plan{Title: "x", Steps: []Step{step("a", "read")}}); !errors.Is(err, ErrDenied) {
		t.Errorf("a stranger submitted: %v", err)
	}
	if _, err := r.eng.Summary(ctx, r.as(wsA, memberA)); !errors.Is(err, ErrDenied) {
		t.Errorf("a member read the summary: %v", err)
	}
	if _, err := r.eng.Summary(ctx, r.as(wsA, ownerA)); err != nil {
		t.Errorf("the owner cannot: %v", err)
	}
}

func TestSubmitIsIdempotentAndKeyBoundToPlan(t *testing.T) {
	r := newRig(t, "read")
	ctx := context.Background()
	actor := r.as(wsA, memberA)
	plan := Plan{Title: "Once", Steps: []Step{step("a", "read")}}
	first, _, created, err := r.eng.Submit(ctx, actor, "objective-0011", plan)
	if err != nil || !created {
		t.Fatalf("first submit: %v created=%v", err, created)
	}
	r.eng.Wait()
	again, _, created, err := r.eng.Submit(ctx, actor, "objective-0011", plan)
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("second submit: %v created=%v id %d vs %d", err, created, again.ID, first.ID)
	}
	r.eng.Wait()
	if n := r.runner.ran(ExecKey(first.ID, "a")); n != 1 {
		t.Errorf("the tool ran %d times", n)
	}
	other := Plan{Title: "Once", Steps: []Step{step("a", "read"), step("b", "read")}}
	if _, _, _, err := r.eng.Submit(ctx, actor, "objective-0011", other); !errors.Is(err, ErrKeyReused) {
		t.Errorf("a different plan under the same key: %v", err)
	}
	if _, _, _, err := r.eng.Submit(ctx, actor, "short", plan); !errors.Is(err, ErrBadKey) {
		t.Errorf("short key: %v", err)
	}
}

func TestRemovedMemberStopsAtTheNextStep(t *testing.T) {
	r := newRig(t, "one", "two")
	r.runner.tools["one"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
		// The person is removed from the business while their objective runs.
		delete(r.eng.Roles.(roles), [2]int{wsA, memberA})
		r.runner.mu.Lock()
		r.runner.denied = true
		r.runner.mu.Unlock()
		return json.RawMessage(`{}`), nil
	}
	obj, _, _, err := r.create(context.Background(), r.as(wsA, memberA), "objective-0012",
		Plan{Title: "Gone", Steps: []Step{step("one", "one"), step("two", "two", "one")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Drive(context.Background(), wsA, obj.ID); err != nil {
		t.Fatal(err)
	}
	if r.runner.ran(ExecKey(obj.ID, "two")) != 0 {
		t.Error("a step ran after the person lost access")
	}
	o, _, _ := r.store.Get(context.Background(), wsA, obj.ID)
	if o.Status != ObjectiveFailed {
		t.Errorf("objective %s", o.Status)
	}
}

func TestUnknownExecutorStatusFailsClosed(t *testing.T) {
	r := newRig(t, "gated", "after")
	r.runner.force = map[string]string{"gated": "needs_approval"}
	obj := r.submit(t, r.as(wsA, memberA), "objective-0013", Plan{Title: "Closed", Steps: []Step{step("a", "gated"), step("b", "after", "a")}})
	if obj.Status != ObjectiveFailed || r.store.status(t, obj.ID, "a") != TaskFailed || r.store.status(t, obj.ID, "b") != TaskSkipped {
		t.Errorf("objective %s, a=%s, b=%s", obj.Status, r.store.status(t, obj.ID, "a"), r.store.status(t, obj.ID, "b"))
	}
	if r.runner.ran(ExecKey(obj.ID, "a")) != 1 || r.runner.ran(ExecKey(obj.ID, "b")) != 0 {
		t.Errorf("a ran %d times, b %d", r.runner.ran(ExecKey(obj.ID, "a")), r.runner.ran(ExecKey(obj.ID, "b")))
	}
}

func TestResolveInputErrors(t *testing.T) {
	outs := map[string]json.RawMessage{"a": json.RawMessage(`{"x":[1,2],"s":"hi"}`)}
	for name, in := range map[string]string{
		"missing key":      `{"v":{"from":"a","path":"nope"}}`,
		"bad index":        `{"v":{"from":"a","path":"x.5"}}`,
		"through a string": `{"v":{"from":"a","path":"s.z"}}`,
		"not a dependency": `{"v":{"from":"b","path":"x"}}`,
	} {
		_, err := resolveInput(json.RawMessage(in), []string{"a"}, outs)
		var f *Failure
		if !errors.As(err, &f) || f.Retryable {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := resolveInput(json.RawMessage(`{"v":{"from":"a","path":"x.1"},"w":[{"from":"a","path":"s"}]}`), []string{"a"}, outs)
	if err != nil || !strings.Contains(string(got), `"v":2`) || !strings.Contains(string(got), `["hi"]`) {
		t.Errorf("resolved %s, %v", got, err)
	}
}

// The plan is checked when each step runs, not only at submit (#641): an
// objective started on a plan that later lost Aum stops at its next step,
// and nothing behind that step runs.
func TestPlanCheckedWhenEachStepRuns(t *testing.T) {
	t.Run("downgrade while running", func(t *testing.T) {
		r := newRig(t, "one", "two")
		r.runner.tools["one"] = func(context.Context, int, json.RawMessage) (json.RawMessage, error) {
			r.plans.set(wsA, false) // the plan ends while the first step runs
			return json.RawMessage(`{}`), nil
		}
		obj := r.submit(t, r.as(wsA, memberA), "objective-plan-1",
			Plan{Title: "Downgraded", Steps: []Step{step("one", "one"), step("two", "two", "one"), step("three", "two", "two")}})
		if r.runner.ran(ExecKey(obj.ID, "two")) != 0 || r.runner.ran(ExecKey(obj.ID, "three")) != 0 {
			t.Fatal("a step ran after the plan lost Aum")
		}
		if obj.Status != ObjectiveFailed || r.store.status(t, obj.ID, "two") != TaskFailed || r.store.status(t, obj.ID, "three") != TaskSkipped {
			t.Errorf("objective %s, two=%s, three=%s", obj.Status, r.store.status(t, obj.ID, "two"), r.store.status(t, obj.ID, "three"))
		}
		if tsk := r.store.byRef(obj.ID, "two"); tsk.Error != msgPlanRemoved {
			t.Errorf("error = %q", tsk.Error)
		}
	})

	t.Run("approval after downgrade", func(t *testing.T) {
		r := newRig(t, "draft", "report")
		plan := Plan{Title: "Sale", Steps: []Step{step("draft", "draft"), {Ref: "ok", Approval: true, After: []string{"draft"}}, step("report", "report", "ok")}}
		obj := r.submit(t, r.as(wsA, memberA), "objective-plan-2", plan)
		if r.store.status(t, obj.ID, "ok") != TaskAwaitingApproval {
			t.Fatalf("gate %s", r.store.status(t, obj.ID, "ok"))
		}
		r.plans.set(wsA, false) // weeks later, the month is over
		if _, err := r.eng.Decide(context.Background(), r.as(wsA, ownerA), obj.ID, "ok", true); err != nil {
			t.Fatal(err)
		}
		r.eng.Wait()
		if r.runner.ran(ExecKey(obj.ID, "report")) != 0 {
			t.Fatal("approving a waiting step ran a tool for a business whose plan lost Aum")
		}
		if got := r.store.status(t, obj.ID, "report"); got != TaskFailed {
			t.Errorf("report = %s", got)
		}
	})

	t.Run("other business unaffected", func(t *testing.T) {
		r := newRig(t, "one")
		r.plans.set(wsB, false)
		obj := r.submit(t, r.as(wsA, memberA), "objective-plan-3", Plan{Title: "Fine", Steps: []Step{step("one", "one")}})
		if obj.Status != ObjectiveSucceeded {
			t.Errorf("objective %s", obj.Status)
		}
	})

	t.Run("check fails: retried, never run", func(t *testing.T) {
		r := newRig(t, "one")
		r.plans.err = errors.New("db down")
		obj := r.submit(t, r.as(wsA, memberA), "objective-plan-4", Plan{Title: "Unknown", Steps: []Step{{Ref: "one", Tool: "one", MaxAttempts: 2}}})
		r.clock.Advance(time.Hour)
		if _, err := r.eng.ResumeOpen(context.Background()); err != nil {
			t.Fatal(err)
		}
		if r.runner.ran(ExecKey(obj.ID, "one")) != 0 {
			t.Fatal("a step ran when the plan could not be checked")
		}
		o, _, _ := r.store.Get(context.Background(), wsA, obj.ID)
		if o.Status != ObjectiveFailed || r.plans.checks < 2 {
			t.Errorf("objective %s after %d checks", o.Status, r.plans.checks)
		}
	})

	t.Run("no plan check wired runs nothing", func(t *testing.T) {
		r := newRig(t, "one")
		r.eng.Plans = nil
		obj := r.submit(t, r.as(wsA, memberA), "objective-plan-5", Plan{Title: "Unwired", Steps: []Step{step("one", "one")}})
		if r.runner.ran(ExecKey(obj.ID, "one")) != 0 || obj.Status != ObjectiveFailed {
			t.Errorf("objective %s, ran %d", obj.Status, r.runner.ran(ExecKey(obj.ID, "one")))
		}
	})
}

// ListFilter.normalize clamps and checks without a database (#949).
func TestListFilterNormalize(t *testing.T) {
	f, err := ListFilter{Limit: 500, Before: -3, Query: "  tea  ", Status: SessionBlocked}.normalize()
	if err != nil || f.Limit != MaxListLimit || f.Before != 0 || f.Query != "tea" {
		t.Errorf("got %+v, %v", f, err)
	}
	if f, _ := (ListFilter{}).normalize(); f.Limit != DefaultListLimit {
		t.Errorf("default limit %d", f.Limit)
	}
	for _, bad := range []string{"stopped", "RUNNING", "all"} {
		if _, err := (ListFilter{Status: bad}).normalize(); err == nil {
			t.Errorf("status %q accepted", bad)
		}
	}
}

// The stalled-worker alert (#960) reads the time of the last completed
// pass. It is unset until Run starts and moves forward with each pass.
func TestRunRecordsHeartbeatEachPass(t *testing.T) {
	r := newRig(t, "x")
	if !r.eng.LastPass().IsZero() {
		t.Fatal("LastPass is set before Run starts")
	}
	start := r.clock.Now()
	var seen []time.Time
	r.eng.Sleep = func(ctx context.Context, d time.Duration) error {
		seen = append(seen, r.eng.LastPass())
		if len(seen) == 2 {
			return context.Canceled
		}
		r.clock.Advance(time.Minute)
		return nil
	}
	r.eng.Run(context.Background(), time.Minute)
	if len(seen) != 2 || !seen[0].Equal(start) || !seen[1].Equal(start.Add(time.Minute)) {
		t.Fatalf("heartbeats %v, want %v then a minute later", seen, start)
	}
}
