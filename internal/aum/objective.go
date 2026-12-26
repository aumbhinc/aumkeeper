package aum

// Objectives (#641): a plan of tool steps with dependencies that Aum carries
// through to the end. The engine adds ordering, parallelism, retries and
// recovery on top of the executor; it adds no executor and no registry.
// Every step runs through Executor.Execute under the key
// aumobj-<objective>-<ref>, so the executor's idempotency record is what
// stops a step from repeating a side effect, however often it is dispatched
// (a retry, a second worker, a restart).
//
// What the engine promises:
//
//   - A step starts only when every step it depends on has succeeded and
//     been verified. A step whose dependency failed, was skipped or was
//     cancelled is skipped, never run.
//   - At most Plan.MaxParallel steps of one objective run at once, counted
//     in the database, so a second worker cannot exceed it. Engine.Workers
//     bounds all objectives in one process.
//   - A step may be dispatched again after a crash, but a result the
//     executor already holds is returned, not produced again. A step whose
//     tool is not safe to rerun and was cut off is reported as interrupted.
//   - Tools stay read or draft. A step that must wait for a person is an
//     approval step; nothing past it runs until a person approves.
//   - Steps run as the person who submitted the objective, rechecked
//     against the database on every dispatch: a removed member's objective
//     stops at its next step.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aumkeeper/internal/domain"
)

// Task statuses.
const (
	TaskPending          = "pending"
	TaskRunning          = "running"
	TaskAwaitingApproval = "awaiting_approval"
	TaskSucceeded        = "succeeded"
	TaskFailed           = "failed"
	TaskSkipped          = "skipped"
	TaskCancelled        = "cancelled"
)

// Objective statuses.
const (
	ObjectiveRunning   = "running"
	ObjectivePaused    = "paused"
	ObjectiveSucceeded = "succeeded"
	ObjectiveFailed    = "failed"
	ObjectiveCancelled = "cancelled"
)

// SessionBlocked is a list-only status: the objective is running and a
// step waits for a person's approval (#949).
const SessionBlocked = "blocked"

// Limits on a session list.
const (
	DefaultListLimit = 30
	MaxListLimit     = 100
)

// ListFilter narrows a list of objectives (#949). The zero value lists
// everything, newest first, DefaultListLimit at a time.
type ListFilter struct {
	// Status is "", one of the objective statuses, or SessionBlocked.
	// "running" leaves out blocked objectives.
	Status string
	// Query matches titles containing it, ignoring case.
	Query string
	// Before lists only objectives with a smaller id (the next page).
	Before int64
	// Limit is clamped to 1..MaxListLimit; zero means DefaultListLimit.
	Limit int
	// RequestedBy, if non-zero, lists only that person's objectives. The
	// engine sets it; callers cannot widen it.
	RequestedBy int
}

// Session is one row of a session list: an objective with how far it got.
type Session struct {
	Objective
	// Blocked is true while a step waits for approval.
	Blocked    bool `json:"blocked"`
	StepsDone  int  `json:"steps_done"`
	StepsTotal int  `json:"steps_total"`
}

// Limits on a plan.
const (
	MaxSteps          = 30
	DefaultParallel   = 2
	MaxParallel       = 8
	DefaultAttempts   = 3
	MaxAttempts       = 5
	maxTitle          = 120
	defaultBackoff    = 2 * time.Second
	maxBackoff        = 5 * time.Minute
	defaultMaxWait    = 30 * time.Second
	defaultWorkers    = 8
	defaultTaskLease  = DefaultLease + 30*time.Second
	resumeBatch       = 50
	stepFailedMessage = "A step it depends on did not finish, so this step was not run."
)

// Errors specific to objectives.
var (
	ErrNotAwaiting = errors.New("aum: that step is not waiting for approval")
	ErrStale       = errors.New("aum: the task was taken over or cancelled")
	// ErrFinished is returned for a pause or resume of a session that has
	// already succeeded, failed or been stopped.
	ErrFinished = errors.New("aum: that session has already finished")
)

// PlanError is a plan the person can fix; Message is shown as is.
type PlanError struct{ Message string }

func (e *PlanError) Error() string { return e.Message }

// Step is one task of a plan. A step with Tool runs that tool; a step with
// Approval and no Tool waits for a person to approve it.
type Step struct {
	Ref         string          `json:"ref"`
	Tool        string          `json:"tool,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	After       []string        `json:"after,omitempty"`
	Approval    bool            `json:"approval,omitempty"`
	MaxAttempts int             `json:"max_attempts,omitempty"`
}

// Plan is what a person (or Aum, for a person) submits.
type Plan struct {
	Title       string `json:"title"`
	MaxParallel int    `json:"max_parallel,omitempty"`
	Steps       []Step `json:"steps"`
}

// Objective is the stored record of a plan.
type Objective struct {
	ID            int64      `json:"id"`
	WorkspaceID   int        `json:"-"`
	RequestedBy   int        `json:"-"`
	Key           string     `json:"-"`
	PlanHash      string     `json:"-"`
	Title         string     `json:"title"`
	Status        string     `json:"status"`
	MaxParallel   int        `json:"max_parallel"`
	Interventions int        `json:"interventions"`
	CreatedAt     time.Time  `json:"created_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
}

// Task is the stored state of one step.
type Task struct {
	ID          int64           `json:"-"`
	ObjectiveID int64           `json:"-"`
	Seq         int             `json:"-"`
	Ref         string          `json:"ref"`
	Tool        string          `json:"tool,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	Deps        []string        `json:"after,omitempty"`
	Status      string          `json:"status"`
	Attempts    int             `json:"attempts"`
	MaxAttempts int             `json:"max_attempts"`
	NotBefore   time.Time       `json:"not_before"`
	LeaseUntil  *time.Time      `json:"-"`
	Output      json.RawMessage `json:"output,omitempty"`
	Error       string          `json:"error,omitempty"`
	Verified    bool            `json:"verified"`
	// Evidence is what the step reported it checked, kept when it
	// succeeded (#918); for an approval step, the approval itself. Verified
	// is the engine's record that the executor accepted the result; what a
	// person is shown is Verification, which needs evidence.
	Evidence []Evidence `json:"evidence"`
}

// Verification says how the step's result was checked: VerificationChecked
// only when it succeeded with evidence; VerificationNone when it succeeded
// but reported nothing it checked; VerificationNotDone otherwise.
func (t Task) Verification() string {
	switch {
	case t.Status != TaskSucceeded:
		return VerificationNotDone
	case t.Verified && len(t.Evidence) > 0:
		return VerificationChecked
	default:
		return VerificationNone
	}
}

// MarshalJSON shows a step as verified only when it has evidence (#918): a
// step that ran and checked nothing reads "verified": false and
// "verification": "nothing_verified", never as verified.
func (t Task) MarshalJSON() ([]byte, error) {
	type plain Task
	v := t.Verification()
	ev := t.Evidence
	if ev == nil {
		ev = []Evidence{}
	}
	return json.Marshal(struct {
		plain
		Verified     bool       `json:"verified"`
		Verification string     `json:"verification"`
		Evidence     []Evidence `json:"evidence"`
	}{plain(t), v == VerificationChecked, v, ev})
}

// ExecKey is the executor's idempotency key for the task.
func (t Task) ExecKey() string { return ExecKey(t.ObjectiveID, t.Ref) }

// ExecKey is the executor key for a step of an objective.
func ExecKey(objectiveID int64, ref string) string {
	return "aumobj-" + strconv.FormatInt(objectiveID, 10) + "-" + ref
}

// Event is one line of an objective's audit trail.
type Event struct {
	ID        int64     `json:"id"`
	ActorID   int       `json:"actor_id,omitempty"`
	TaskRef   string    `json:"task,omitempty"`
	Event     string    `json:"event"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt time.Time `json:"at"`
	// Evidence is what a step reported it checked, on the line that
	// records it succeeding or being approved (#918).
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Stats is how objectives are doing in one business.
type Stats struct {
	Total         int     `json:"total"`
	Running       int     `json:"running"`
	Succeeded     int     `json:"succeeded"`
	Failed        int     `json:"failed"`
	Cancelled     int     `json:"cancelled"`
	Interventions int     `json:"interventions"`
	AvgSeconds    float64 `json:"avg_seconds_to_complete"`
	// Interventions per succeeded objective, to show how much a person had
	// to do.
	InterventionsPerCompleted float64 `json:"interventions_per_completed"`
}

// Claimed is what a Claim hands the engine.
type Claimed struct {
	// Tasks are the tasks now running for this worker, with Attempts
	// counting this dispatch.
	Tasks []Task
	// Outputs holds the output of every succeeded task, by ref, for steps
	// that take an earlier result as input.
	Outputs map[string]json.RawMessage
	// NextAt is when the earliest waiting retry is due, if any, so the
	// engine can wait for it instead of polling.
	NextAt *time.Time
}

// OutcomeKind says how a dispatch ended.
type OutcomeKind string

// Outcomes of one dispatch.
const (
	OutcomeSucceeded OutcomeKind = "succeeded"
	OutcomeRetry     OutcomeKind = "retry"
	OutcomeFailed    OutcomeKind = "failed"
	OutcomeCancelled OutcomeKind = "cancelled"
	// OutcomeRelease hands the task back without using an attempt, for a
	// run another worker holds.
	OutcomeRelease OutcomeKind = "release"
)

// Outcome is a dispatch's result.
type Outcome struct {
	Kind      OutcomeKind
	Output    json.RawMessage
	Verified  bool
	Error     string
	NotBefore time.Time
	// Evidence is what the step reported it checked; kept only on success.
	Evidence []Evidence
}

// OpenRef names an objective that has work to do now.
type OpenRef struct {
	WorkspaceID int
	ID          int64
}

// ObjectiveStore keeps objectives. Every method is scoped to one workspace,
// except Open, which only names objectives for a worker to drive; the worker
// then acts as the objective's requester inside that workspace.
//
// Create makes the objective and its tasks, or, when the key was used before
// by the same person for the same plan, returns the stored one with
// created false. It returns ErrKeyReused for a different plan or person.
//
// Claim, in one transaction and holding the objective's row lock, returns
// expired running tasks to pending, gives up on tasks out of attempts,
// skips tasks whose dependencies cannot succeed, moves approval steps whose
// dependencies succeeded to awaiting approval, and starts as many runnable
// tasks as the objective's MaxParallel leaves free.
//
// Complete stores a dispatch's outcome only if the task is still running at
// that attempt; otherwise it returns ErrStale.
type ObjectiveStore interface {
	Create(ctx context.Context, workspaceID, actorID int, key string, p Plan, hash string, now time.Time) (Objective, []Task, bool, error)
	Get(ctx context.Context, workspaceID int, id int64) (Objective, []Task, error)
	// KeyUsed reports whether the business already has an objective made
	// with key.
	KeyUsed(ctx context.Context, workspaceID int, key string) (bool, error)
	Events(ctx context.Context, workspaceID int, id int64) ([]Event, error)
	Claim(ctx context.Context, workspaceID int, id int64, now, lease time.Time) (Claimed, error)
	Complete(ctx context.Context, workspaceID int, taskID int64, attempt int, o Outcome, now time.Time) error
	Approve(ctx context.Context, workspaceID, actorID int, id int64, ref string, approve bool, now time.Time) (Task, error)
	// Cancel stops the objective and returns the executor keys of the tasks
	// that were running.
	Cancel(ctx context.Context, workspaceID, actorID int, id int64, now time.Time) (Objective, []string, error)
	// Pause stops new steps from starting; running steps finish. Pausing a
	// paused objective changes nothing; a finished one is ErrFinished.
	Pause(ctx context.Context, workspaceID, actorID int, id int64, now time.Time) (Objective, error)
	// Resume lets a paused objective carry on. Resuming a running one
	// changes nothing; a finished one is ErrFinished.
	Resume(ctx context.Context, workspaceID, actorID int, id int64, now time.Time) (Objective, error)
	Settle(ctx context.Context, workspaceID int, id int64, now time.Time) (Objective, error)
	Open(ctx context.Context, now time.Time, limit int) ([]OpenRef, error)
	Stats(ctx context.Context, workspaceID int) (Stats, error)
	// List returns a business's objectives, newest first, narrowed by f.
	List(ctx context.Context, workspaceID int, f ListFilter) ([]Session, error)
}

// StepRunner is the executor, as the engine uses it.
type StepRunner interface {
	Execute(ctx context.Context, actor Actor, name, key string, input json.RawMessage) (Result, error)
	Cancel(ctx context.Context, actor Actor, key string) (Result, error)
}

// RoleLookup reads a person's role in a business from the database.
type RoleLookup interface {
	MemberRole(ctx context.Context, workspaceID, userID int) (string, error)
}

// PlanCheck says whether a business's plan includes Aum now. The engine asks
// it before every step it dispatches, not only when the objective is
// submitted, because an objective can outlive the plan that started it: a
// downgrade, the end of the complimentary month, or a person approving a
// waiting step weeks later.
type PlanCheck interface {
	AllowsAum(ctx context.Context, workspaceID int) (bool, error)
}

// Engine drives objectives.
type Engine struct {
	Runner StepRunner
	Tools  *Registry
	Store  ObjectiveStore
	Roles  RoleLookup
	// Plans is checked before each step runs. Nil refuses every step, so
	// an engine wired without it runs nothing (fail closed).
	Plans PlanCheck

	// Claims lets only one request at a time plan a given session form
	// (#1577). Nil leaves two that arrive together to both ask the model.
	Claims *Executor

	// Workers bounds the tasks running at once in this process, across all
	// objectives. Zero means 8.
	Workers int
	// Lease is how long a dispatched task is held before another worker may
	// take it back. Zero means a little longer than the executor's lease.
	Lease time.Duration
	// Backoff is the first retry delay, doubling up to five minutes. Zero
	// means two seconds.
	Backoff time.Duration
	// MaxWait is the longest Drive waits in place for a retry that is due
	// soon; later retries are picked up by ResumeOpen. Zero means 30s.
	MaxWait time.Duration
	// BaseContext is the context background work runs under (Kick); nil
	// means Background. Cancel it to stop workers at shutdown.
	BaseContext context.Context
	// Now and Sleep are the clock; nil means the real ones.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	once sync.Once
	sem  chan struct{}
	// passAt is when Run last completed a pass (unix nanoseconds), for the
	// stalled-worker alert (#960). Zero until Run starts.
	passAt atomic.Int64
	wg     sync.WaitGroup
}

func (e *Engine) init() {
	e.once.Do(func() {
		n := e.Workers
		if n <= 0 {
			n = defaultWorkers
		}
		e.sem = make(chan struct{}, n)
	})
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) lease() time.Duration {
	if e.Lease > 0 {
		return e.Lease
	}
	return defaultTaskLease
}

func (e *Engine) maxWait() time.Duration {
	if e.MaxWait > 0 {
		return e.MaxWait
	}
	return defaultMaxWait
}

func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryDelay is the wait before attempt number attempts+1.
func (e *Engine) retryDelay(attempts int) time.Duration {
	base := e.Backoff
	if base <= 0 {
		base = defaultBackoff
	}
	d := base
	for i := 1; i < attempts && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

// Wait blocks until background drives started with Kick have returned.
func (e *Engine) Wait() { e.wg.Wait() }

var refPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Normalize checks a plan and fills its defaults. The tools must be
// registered; whether the actor may run them is checked by Submit.
func (p Plan) Normalize(tools *Registry) (Plan, error) {
	bad := func(format string, a ...any) (Plan, error) {
		return Plan{}, &PlanError{Message: fmt.Sprintf(format, a...)}
	}
	p.Title = strings.TrimSpace(p.Title)
	switch {
	case p.Title == "" || len([]rune(p.Title)) > maxTitle:
		return bad("Give the objective a title of up to %d characters.", maxTitle)
	case len(p.Steps) == 0 || len(p.Steps) > MaxSteps:
		return bad("An objective needs 1 to %d steps.", MaxSteps)
	case p.MaxParallel < 0 || p.MaxParallel > MaxParallel:
		return bad("At most %d steps can run at once.", MaxParallel)
	}
	if p.MaxParallel == 0 {
		p.MaxParallel = DefaultParallel
	}
	index := make(map[string]int, len(p.Steps))
	steps := make([]Step, len(p.Steps))
	for i, s := range p.Steps {
		if !refPattern.MatchString(s.Ref) {
			return bad("Step %d needs a name of lowercase letters, digits and underscores, starting with a letter.", i+1)
		}
		if _, dup := index[s.Ref]; dup {
			return bad("Two steps are named %q.", s.Ref)
		}
		index[s.Ref] = i
		switch {
		case s.Approval && s.Tool != "":
			return bad("Step %q cannot be both an approval and a tool.", s.Ref)
		case !s.Approval && s.Tool == "":
			return bad("Step %q needs a tool, or approval set.", s.Ref)
		case s.MaxAttempts < 0 || s.MaxAttempts > MaxAttempts:
			return bad("Step %q can try at most %d times.", s.Ref, MaxAttempts)
		}
		if s.MaxAttempts == 0 {
			s.MaxAttempts = DefaultAttempts
		}
		if s.Approval {
			if len(s.Input) != 0 {
				return bad("Approval step %q takes no input.", s.Ref)
			}
			s.MaxAttempts = 1
		} else {
			if _, ok := tools.Lookup(s.Tool); !ok {
				return bad("Step %q uses a tool that is not available.", s.Ref)
			}
			if len(s.Input) == 0 {
				s.Input = json.RawMessage(`{}`)
			}
			canon, err := canonical(s.Input)
			if err != nil {
				return bad("Step %q needs its input as one JSON object under 64 KB.", s.Ref)
			}
			s.Input = canon
		}
		after := slices.Clone(s.After)
		slices.Sort(after)
		s.After = slices.Compact(after)
		steps[i] = s
	}
	// Dependencies must exist, and the plan must not loop.
	for _, s := range steps {
		for _, d := range s.After {
			if d == s.Ref {
				return bad("Step %q cannot wait for itself.", s.Ref)
			}
			if _, ok := index[d]; !ok {
				return bad("Step %q waits for %q, which is not in the plan.", s.Ref, d)
			}
		}
		for _, ref := range inputRefs(s.Input) {
			if !slices.Contains(s.After, ref) {
				return bad("Step %q uses the result of %q, so it must list it in after.", s.Ref, ref)
			}
		}
	}
	if cycle := findCycle(steps, index); cycle != "" {
		return bad("The steps loop back on themselves at %q.", cycle)
	}
	p.Steps = steps
	return p, nil
}

// findCycle returns a step on a dependency cycle, or "".
func findCycle(steps []Step, index map[string]int) string {
	indeg := make([]int, len(steps))
	users := make([][]int, len(steps))
	for i, s := range steps {
		indeg[i] = len(s.After)
		for _, d := range s.After {
			users[index[d]] = append(users[index[d]], i)
		}
	}
	var queue []int
	for i, n := range indeg {
		if n == 0 {
			queue = append(queue, i)
		}
	}
	seen := 0
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		seen++
		for _, u := range users[i] {
			if indeg[u]--; indeg[u] == 0 {
				queue = append(queue, u)
			}
		}
	}
	if seen == len(steps) {
		return ""
	}
	for i, n := range indeg {
		if n > 0 {
			return steps[i].Ref
		}
	}
	return ""
}

// Hash identifies a normalized plan, so a repeated submission is told from
// a different plan sent under the same key.
func (p Plan) Hash() string {
	b, _ := json.Marshal(p)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// placeholder reports whether v is {"from": ref, "path": path}: the result
// of an earlier step, put into an input.
func placeholder(v any) (ref, path string, ok bool) {
	m, isMap := v.(map[string]any)
	if !isMap || len(m) != 2 {
		return "", "", false
	}
	ref, ok1 := m["from"].(string)
	path, ok2 := m["path"].(string)
	return ref, path, ok1 && ok2
}

// inputRefs lists the steps an input takes results from.
func inputRefs(input json.RawMessage) []string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return nil
	}
	var refs []string
	var walk func(any)
	walk = func(v any) {
		if ref, _, ok := placeholder(v); ok {
			refs = append(refs, ref)
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(v)
	return refs
}

// resolveInput puts earlier results into a step's input. An input without
// placeholders is returned as it is.
func resolveInput(raw json.RawMessage, deps []string, outs map[string]json.RawMessage) (json.RawMessage, error) {
	if len(inputRefs(raw)) == 0 {
		return raw, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, &Failure{Message: "That step's input was not readable."}
	}
	var walk func(any) (any, error)
	walk = func(v any) (any, error) {
		if ref, path, ok := placeholder(v); ok {
			if !slices.Contains(deps, ref) {
				return nil, &Failure{Message: fmt.Sprintf("This step uses %q, which it does not wait for.", ref)}
			}
			return lookup(outs[ref], ref, path)
		}
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				r, err := walk(c)
				if err != nil {
					return nil, err
				}
				x[k] = r
			}
		case []any:
			for i, c := range x {
				r, err := walk(c)
				if err != nil {
					return nil, err
				}
				x[i] = r
			}
		}
		return v, nil
	}
	out, err := walk(v)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, &Failure{Message: "That step's input was not readable."}
	}
	return b, nil
}

// lookup follows a dotted path (object keys, array positions) in a step's
// output.
func lookup(out json.RawMessage, ref, path string) (any, error) {
	miss := &Failure{Message: fmt.Sprintf("The result of %q has no %q.", ref, path)}
	if len(out) == 0 {
		return nil, miss
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	dec.UseNumber()
	var cur any
	if err := dec.Decode(&cur); err != nil {
		return nil, miss
	}
	for _, seg := range strings.Split(path, ".") {
		switch x := cur.(type) {
		case map[string]any:
			next, ok := x[seg]
			if !ok {
				return nil, miss
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(x) {
				return nil, miss
			}
			cur = x[i]
		default:
			return nil, miss
		}
	}
	return cur, nil
}

// member checks the actor against the database. Only members run
// objectives; a specialist's grant does not reach them.
func (e *Engine) member(ctx context.Context, actor Actor) (Actor, error) {
	if actor.WorkspaceID <= 0 || actor.UserID <= 0 {
		return Actor{}, ErrDenied
	}
	role, err := e.Roles.MemberRole(ctx, actor.WorkspaceID, actor.UserID)
	if err != nil {
		return Actor{}, err
	}
	if role == "" {
		return Actor{}, ErrDenied
	}
	actor.Role = role
	return actor, nil
}

func isManager(role string) bool { return role == domain.RoleOwner || role == domain.RoleAdmin }

// Submit stores a plan and starts it. The same key, person and plan return
// the stored objective without starting anything twice.
func (e *Engine) Submit(ctx context.Context, actor Actor, key string, p Plan) (Objective, []Task, bool, error) {
	if !validKey(key) || len(key) > 100 {
		return Objective{}, nil, false, ErrBadKey
	}
	actor, err := e.member(ctx, actor)
	if err != nil {
		return Objective{}, nil, false, err
	}
	p, err = p.Normalize(e.Tools)
	if err != nil {
		return Objective{}, nil, false, err
	}
	// Refuse at once what the person could not run step by step.
	for _, s := range p.Steps {
		if s.Tool == "" {
			continue
		}
		tool, _ := e.Tools.Lookup(s.Tool)
		if err := tool.Authorize(ctx, actor); err != nil {
			return Objective{}, nil, false, ErrDenied
		}
	}
	obj, tasks, created, err := e.Store.Create(ctx, actor.WorkspaceID, actor.UserID, key, p, p.Hash(), e.now())
	if err != nil {
		return Objective{}, nil, false, err
	}
	if created {
		e.Kick(actor.WorkspaceID, obj.ID)
	}
	return obj, tasks, created, nil
}

// visible loads an objective for an actor: the person who submitted it, or
// an owner or admin of the business. Anyone else gets ErrNotFound, as for
// an objective that does not exist.
func (e *Engine) visible(ctx context.Context, actor Actor, id int64) (Actor, Objective, []Task, error) {
	actor, err := e.member(ctx, actor)
	if err != nil {
		return Actor{}, Objective{}, nil, err
	}
	obj, tasks, err := e.Store.Get(ctx, actor.WorkspaceID, id)
	if err != nil {
		return Actor{}, Objective{}, nil, err
	}
	if obj.RequestedBy != actor.UserID && !isManager(actor.Role) {
		return Actor{}, Objective{}, nil, ErrNotFound
	}
	return actor, obj, tasks, nil
}

// Status returns an objective with its tasks.
func (e *Engine) Status(ctx context.Context, actor Actor, id int64) (Objective, []Task, error) {
	_, obj, tasks, err := e.visible(ctx, actor, id)
	return obj, tasks, err
}

// Trail returns an objective's audit trail.
func (e *Engine) Trail(ctx context.Context, actor Actor, id int64) ([]Event, error) {
	actor, _, _, err := e.visible(ctx, actor, id)
	if err != nil {
		return nil, err
	}
	return e.Store.Events(ctx, actor.WorkspaceID, id)
}

// List returns the objectives an actor may see, newest first: every
// objective in the business for an owner or admin, only their own for
// anyone else, the same rule as Status (#949).
func (e *Engine) List(ctx context.Context, actor Actor, f ListFilter) ([]Session, error) {
	actor, err := e.member(ctx, actor)
	if err != nil {
		return nil, err
	}
	f, err = f.normalize()
	if err != nil {
		return nil, err
	}
	f.RequestedBy = 0
	if !isManager(actor.Role) {
		f.RequestedBy = actor.UserID
	}
	return e.Store.List(ctx, actor.WorkspaceID, f)
}

// normalize checks and clamps a filter.
func (f ListFilter) normalize() (ListFilter, error) {
	switch f.Status {
	case "", ObjectiveRunning, ObjectivePaused, ObjectiveSucceeded, ObjectiveFailed, ObjectiveCancelled, SessionBlocked:
	default:
		return ListFilter{}, &PlanError{Message: "Filter by running, paused, blocked, succeeded, failed or cancelled."}
	}
	f.Query = strings.TrimSpace(f.Query)
	if len([]rune(f.Query)) > maxTitle {
		return ListFilter{}, &PlanError{Message: "That search is too long."}
	}
	if f.Before < 0 {
		f.Before = 0
	}
	switch {
	case f.Limit <= 0:
		f.Limit = DefaultListLimit
	case f.Limit > MaxListLimit:
		f.Limit = MaxListLimit
	}
	return f, nil
}

// Summary returns how objectives are doing, for an owner or admin.
func (e *Engine) Summary(ctx context.Context, actor Actor) (Stats, error) {
	actor, err := e.member(ctx, actor)
	if err != nil {
		return Stats{}, err
	}
	if !isManager(actor.Role) {
		return Stats{}, ErrDenied
	}
	return e.Store.Stats(ctx, actor.WorkspaceID)
}

// Decide approves or rejects a waiting approval step and carries on. The
// person who submitted the objective, or an owner or admin, may decide.
func (e *Engine) Decide(ctx context.Context, actor Actor, id int64, ref string, approve bool) (Task, error) {
	actor, _, _, err := e.visible(ctx, actor, id)
	if err != nil {
		return Task{}, err
	}
	t, err := e.Store.Approve(ctx, actor.WorkspaceID, actor.UserID, id, ref, approve, e.now())
	if err != nil {
		return Task{}, err
	}
	e.Kick(actor.WorkspaceID, id)
	return t, nil
}

// Cancel stops an objective: nothing more is dispatched, waiting steps are
// cancelled, and running steps are asked to stop. A step already underway
// cannot be recalled; its late result is logged and never reaches the
// objective.
func (e *Engine) Cancel(ctx context.Context, actor Actor, id int64) (Objective, []Task, error) {
	actor, _, _, err := e.visible(ctx, actor, id)
	if err != nil {
		return Objective{}, nil, err
	}
	obj, keys, err := e.Store.Cancel(ctx, actor.WorkspaceID, actor.UserID, id, e.now())
	if err != nil {
		return Objective{}, nil, err
	}
	for _, k := range keys {
		if _, err := e.Runner.Cancel(ctx, actor, k); err != nil && !errors.Is(err, ErrNotFound) {
			log.Printf("⚠️ aum objective %d: cancelling %s: %v", id, k, err)
		}
	}
	_, tasks, err := e.Store.Get(ctx, actor.WorkspaceID, id)
	return obj, tasks, err
}

// Pause holds an objective: no new step starts and steps already running
// finish. Nothing is cancelled, so resuming continues from where it
// stopped. The state is in the database, so a restart leaves it paused: the
// worker only picks up running objectives. The person who submitted it, or
// an owner or admin, may pause.
func (e *Engine) Pause(ctx context.Context, actor Actor, id int64) (Objective, []Task, error) {
	actor, _, _, err := e.visible(ctx, actor, id)
	if err != nil {
		return Objective{}, nil, err
	}
	obj, err := e.Store.Pause(ctx, actor.WorkspaceID, actor.UserID, id, e.now())
	if err != nil {
		return Objective{}, nil, err
	}
	_, tasks, err := e.Store.Get(ctx, actor.WorkspaceID, id)
	return obj, tasks, err
}

// Resume carries a paused objective on. A step that was cut off while it
// was paused is dispatched again under its executor key, so the executor's
// record, not a second run, answers it.
func (e *Engine) Resume(ctx context.Context, actor Actor, id int64) (Objective, []Task, error) {
	actor, _, _, err := e.visible(ctx, actor, id)
	if err != nil {
		return Objective{}, nil, err
	}
	obj, err := e.Store.Resume(ctx, actor.WorkspaceID, actor.UserID, id, e.now())
	if err != nil {
		return Objective{}, nil, err
	}
	e.Kick(actor.WorkspaceID, id)
	_, tasks, err := e.Store.Get(ctx, actor.WorkspaceID, id)
	return obj, tasks, err
}

// Kick drives an objective in the background.
func (e *Engine) Kick(workspaceID int, id int64) {
	ctx := e.BaseContext
	if ctx == nil {
		ctx = context.Background()
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		if err := e.Drive(ctx, workspaceID, id); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("⚠️ aum objective %d: %v", id, err)
		}
	}()
}

// ResumeOpen drives every objective that has work due: after a restart, a
// crash or a retry delay that passed. It returns how many it drove. An
// objective that waits only for a person, or for a retry not yet due, is not
// touched, so an idle system makes one cheap query and nothing more.
func (e *Engine) ResumeOpen(ctx context.Context) (int, error) {
	refs, err := e.Store.Open(ctx, e.now(), resumeBatch)
	if err != nil {
		return 0, err
	}
	for _, r := range refs {
		if err := e.Drive(ctx, r.WorkspaceID, r.ID); err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			log.Printf("⚠️ aum objective %d: %v", r.ID, err)
		}
	}
	return len(refs), nil
}

// Run is the worker: it resumes open objectives now, which is what carries
// work across a restart, and then every interval, until ctx ends. Every
// machine may run it; the objective's row lock and the task leases keep two
// workers from running the same step.
func (e *Engine) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	e.passAt.Store(e.now().UnixNano()) // a first pass that hangs still counts as a stall
	for {
		if _, err := e.ResumeOpen(ctx); err != nil {
			if ctx.Err() == nil {
				log.Printf("⚠️ aum objectives: resume: %v", err)
			}
		} else {
			e.passAt.Store(e.now().UnixNano())
		}
		if err := e.sleep(ctx, interval); err != nil {
			return
		}
	}
}

// LastPass is when Run last completed a pass without error, or when it
// started if none has completed yet. The zero time means Run has not
// started. A pass that fails (the database is down) does not count, so the
// stalled-worker alert (#960) also catches a worker that is running but
// cannot work.
func (e *Engine) LastPass() time.Time {
	n := e.passAt.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// Drive carries one objective as far as it can go now: it claims the next
// eligible tasks, runs them in parallel up to the bound, dispatches what
// their results unlock, and returns when nothing can move without a person,
// a later retry or another worker. It acts as the person who submitted the
// objective, so authority removed since then stops it.
func (e *Engine) Drive(ctx context.Context, workspaceID int, id int64) error {
	e.init()
	obj, _, err := e.Store.Get(ctx, workspaceID, id)
	if err != nil {
		return err
	}
	actor := Actor{WorkspaceID: workspaceID, UserID: obj.RequestedBy}
	done := make(chan struct{}, 64)
	var wg sync.WaitGroup
	inflight := 0
	for {
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return err
		}
		now := e.now()
		c, err := e.Store.Claim(ctx, workspaceID, id, now, now.Add(e.lease()))
		if err != nil {
			wg.Wait()
			return err
		}
		for _, t := range c.Tasks {
			inflight++
			wg.Add(1)
			go func(t Task) {
				defer wg.Done()
				e.sem <- struct{}{}
				defer func() { <-e.sem }()
				e.runTask(ctx, actor, t, c.Outputs)
				done <- struct{}{}
			}(t)
		}
		if inflight > 0 {
			select {
			case <-done:
				inflight--
			case <-ctx.Done():
			}
			continue
		}
		if c.NextAt != nil {
			if wait := c.NextAt.Sub(now); wait <= e.maxWait() {
				if err := e.sleep(ctx, max(wait, 0)); err != nil {
					return err
				}
				continue
			}
		}
		break
	}
	wg.Wait()
	_, err = e.Store.Settle(ctx, workspaceID, id, e.now())
	return err
}

// msgNotAllowed is stored on a step whose requester may no longer run it.
const msgNotAllowed = "This business or person is no longer allowed to run that step."

// runTask runs one claimed task through the executor and stores what came
// of it. When the context ends first it stores nothing: the claim lapses
// and the task is dispatched again, and the executor's record decides
// whether the tool runs.
func (e *Engine) runTask(ctx context.Context, actor Actor, t Task, outs map[string]json.RawMessage) {
	finish := func(o Outcome) {
		// The outcome must be stored even while the process is stopping.
		err := e.Store.Complete(context.WithoutCancel(ctx), actor.WorkspaceID, t.ID, t.Attempts, o, e.now())
		if err != nil && !errors.Is(err, ErrStale) {
			log.Printf("⚠️ aum objective %d task %s: storing outcome: %v", t.ObjectiveID, t.Ref, err)
		}
	}
	fail := func(msg string) { finish(Outcome{Kind: OutcomeFailed, Error: msg}) }
	retry := func(msg string) {
		if t.Attempts >= t.MaxAttempts {
			fail(msg)
			return
		}
		finish(Outcome{Kind: OutcomeRetry, Error: msg, NotBefore: e.now().Add(e.retryDelay(t.Attempts))})
	}

	input, err := resolveInput(t.Input, t.Deps, outs)
	if err != nil {
		var f *Failure
		if errors.As(err, &f) {
			fail(f.Message)
		} else {
			fail(msgInternal)
		}
		return
	}
	// Only members run objectives, so the person who submitted it must
	// still be one now (#914). Someone who has left the team does not
	// carry a queued step on under a specialist's grant, live or revoked:
	// the executor alone would let a grant naming the tool through.
	if _, err := e.member(ctx, actor); err != nil {
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrDenied) {
			fail(msgNotAllowed)
			return
		}
		log.Printf("⚠️ aum objective %d task %s: checking membership: %v", t.ObjectiveID, t.Ref, err)
		retry(msgInternal)
		return
	}
	// The plan is checked when the step runs, not only when the objective
	// was submitted (#641).
	if e.Plans == nil {
		fail(msgPlanRemoved)
		return
	}
	allowed, err := e.Plans.AllowsAum(ctx, actor.WorkspaceID)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Printf("⚠️ aum objective %d task %s: checking the plan: %v", t.ObjectiveID, t.Ref, err)
		retry(msgPlanUnknown)
		return
	}
	if !allowed {
		fail(msgPlanRemoved)
		return
	}
	// The tool may save and read this step's checkpoints (#917).
	res, err := e.Runner.Execute(e.withCheckpoints(ctx, actor.WorkspaceID, t), actor, t.Tool, t.ExecKey(), input)
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, ErrInProgress):
		finish(Outcome{Kind: OutcomeRelease, NotBefore: e.now().Add(e.retryDelay(1))})
		return
	case errors.Is(err, ErrNotEntitled):
		// The plan ended between the check above and the executor's own.
		fail(msgPlanRemoved)
		return
	case errors.Is(err, ErrDenied):
		fail("This business or person is no longer allowed to run that step.")
		return
	case errors.Is(err, ErrUnknownTool), errors.Is(err, ErrBadInput), errors.Is(err, ErrBadKey), errors.Is(err, ErrKeyReused):
		fail("That step could not be started.")
		return
	case err != nil:
		log.Printf("⚠️ aum objective %d task %s: %v", t.ObjectiveID, t.Ref, err)
		retry(msgInternal)
		return
	}
	switch res.Status {
	case StatusSucceeded:
		if !res.Verified {
			fail(msgUnverified)
			return
		}
		finish(Outcome{Kind: OutcomeSucceeded, Output: res.Output, Verified: true, Evidence: res.Evidence})
	case StatusFailed:
		if res.Retryable {
			retry(res.Error)
		} else {
			fail(res.Error)
		}
	case StatusCancelled:
		finish(Outcome{Kind: OutcomeCancelled})
	case StatusRunning:
		finish(Outcome{Kind: OutcomeRelease, NotBefore: e.now().Add(e.retryDelay(1))})
	default:
		// A status this engine does not know, such as a request the owner
		// has to approve first, is not a result: the step did not run. It
		// fails closed, and what waits behind it is skipped.
		log.Printf("⚠️ aum objective %d task %s: executor status %q", t.ObjectiveID, t.Ref, res.Status)
		fail("That step did not run, so nothing after it was run.")
	}
}
