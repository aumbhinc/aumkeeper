package aum

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

// Execution statuses.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Execution is the stored record of one request.
type Execution struct {
	ID          int64
	WorkspaceID int
	RequestedBy int
	Tool        string
	Key         string
	InputHash   string
	Status      string
	Attempts    int
	LeaseUntil  time.Time
	Output      json.RawMessage
	Error       string
	Retryable   bool
	Verified    bool
	// Evidence is what the run reported it checked (#918).
	Evidence []Evidence
}

// Start is what the executor asks the store to begin.
type Start struct {
	WorkspaceID int
	ActorID     int
	Tool        string
	Key         string
	InputHash   string
	Input       json.RawMessage
	Rerunnable  bool
	Now         time.Time
	LeaseUntil  time.Time
	// GrantID is the specialist grant the actor runs under, or 0 for a
	// member. Begin checks it is still live, under lock.
	GrantID int64
}

// Finish is a run's outcome.
type Finish struct {
	Status    string // succeeded or failed
	Output    json.RawMessage
	Error     string
	Retryable bool
	Verified  bool
	// Evidence is kept only with a succeeded run.
	Evidence []Evidence
}

// Store keeps executions and specialist grants. Every method is scoped to
// one workspace.
//
// Begin atomically creates the record for (workspace, key) or decides what
// an existing one means: run is true when the caller now owns a run
// (a new request, a retryable failure, or an interrupted rerunnable one,
// with Attempts counting up); otherwise the returned execution is final.
// It returns ErrKeyReused when the key's tool or input differ or it was
// made by someone else (only the requester may replay it), and
// ErrInProgress while another run holds the lease.
//
// Finish stores the outcome only if the run still owns the record (status
// running at that attempt). Otherwise it returns the record as it is now,
// for example cancelled, and logs the late result.
type Store interface {
	MemberRole(ctx context.Context, workspaceID, userID int) (string, error)
	// Business returns the workspace's country and currency (#1342).
	Business(ctx context.Context, workspaceID int) (assistant.Business, error)
	Begin(ctx context.Context, s Start) (exec Execution, run bool, err error)
	Finish(ctx context.Context, workspaceID int, id int64, attempt int, f Finish) (Execution, error)
	Cancel(ctx context.Context, workspaceID, actorID int, key string) (Execution, error)
	Get(ctx context.Context, workspaceID int, key string) (Execution, error)

	// Access returns the live grant letting userID run tool in the
	// workspace at now, or 0. tool "" matches any live grant.
	Access(ctx context.Context, workspaceID, userID int, tool string, now time.Time) (int64, error)
	// GrantAccess stores a grant if ownerID is the workspace's owner and
	// the specialist is not a member. RevokeAccess ends one at once.
	GrantAccess(ctx context.Context, workspaceID, ownerID int, g Grant) (Grant, error)
	RevokeAccess(ctx context.Context, workspaceID, ownerID int, grantID int64, now time.Time) (Grant, error)
	Grants(ctx context.Context, workspaceID int) ([]Grant, error)
}

// Executor runs registered tools durably.
type Executor struct {
	Tools *Registry
	Store Store
	// Plans says whether the business's plan includes Aum. It is asked at
	// every dispatch, after the person's membership and role (#911), so a
	// downgrade or the end of the complimentary month stops the next run
	// whichever route asked for it. Nil refuses every run (fail closed).
	Plans PlanCheck
	// Lease bounds one run; a run is cancelled when its lease ends, and
	// another request may then take over. Zero means DefaultLease.
	Lease time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// DefaultLease is how long one run may take.
const DefaultLease = 2 * time.Minute

// MaxInput bounds a tool's input.
const MaxInput = 64 << 10

// Result is what the caller learns about a request.
type Result struct {
	ExecutionID int64           `json:"execution_id"`
	Tool        string          `json:"tool"`
	Status      string          `json:"status"`
	Output      json.RawMessage `json:"output,omitempty"`
	Error       string          `json:"error,omitempty"`
	Retryable   bool            `json:"retryable,omitempty"`
	Verified    bool            `json:"verified"`
	Attempts    int             `json:"attempts"`
	// Replayed is true when the result was stored by an earlier request
	// with the same key and the tool did not run now.
	Replayed bool `json:"replayed"`
	// Evidence is what the tool reported it checked (#918); empty when it
	// reported nothing.
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Messages stored for failures that are not the tool's own.
const (
	msgInternal    = "Something went wrong on our side. Nothing was confirmed; try again."
	msgPlanRemoved = "Your plan no longer includes Aum, so this step was not run. Nothing after it was run."
	msgPlanUnknown = "We could not check your plan, so this step did not run. Try again shortly."
	msgUnverified  = "The result could not be checked, so it is not reported as done. Look at it before trying again."
	msgInterrupted = "This request was interrupted before it finished. Check what was done before asking again."
	msgTimedOut    = "This took too long and was stopped. Check what was done before asking again."
)

// execute runs tool name for actor with input, once per key. Execute
// (refusals.go) wraps it to record every refusal.
func (e *Executor) execute(ctx context.Context, actor Actor, name, key string, input json.RawMessage) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	tool, ok := e.Tools.Lookup(name)
	if !ok {
		return Result{}, ErrUnknownTool
	}
	if !validKey(key) {
		return Result{}, ErrBadKey
	}
	now := e.now()
	actor, grant, err := e.dispatch(ctx, actor, tool, now)
	if err != nil {
		return Result{}, err
	}
	canon, err := canonical(input)
	if err != nil {
		return Result{}, err
	}
	// The declared type (#909): nothing is stored or run for an input of
	// the wrong shape.
	if err := e.Tools.Validate(name, canon); err != nil {
		return Result{}, err
	}

	lease := e.Lease
	if lease <= 0 {
		lease = DefaultLease
	}
	exec, run, err := e.Store.Begin(ctx, Start{
		WorkspaceID: actor.WorkspaceID, ActorID: actor.UserID, Tool: name, Key: key,
		InputHash: inputHash(name, canon), Input: canon, Rerunnable: tool.Rerunnable,
		Now: now, LeaseUntil: now.Add(lease), GrantID: grant,
	})
	if err != nil {
		return Result{}, err
	}
	if !run {
		res := result(exec)
		res.Replayed = true
		return res, nil
	}

	f := e.run(ctx, tool, actor, exec, canon, lease)
	done, err := e.Store.Finish(context.WithoutCancel(ctx), actor.WorkspaceID, exec.ID, exec.Attempts, f)
	if err != nil {
		return Result{}, err
	}
	return result(done), nil
}

// run calls the tool and verifies its result. It never panics out.
func (e *Executor) run(ctx context.Context, tool Tool, actor Actor, exec Execution, input json.RawMessage, lease time.Duration) (f Finish) {
	rctx, cancel := context.WithTimeout(ctx, lease)
	defer cancel()
	// What the tool notes it checked, in Run or Verify (#918).
	noted := &evidenceLog{}
	rctx = withEvidence(rctx, noted)
	defer func() {
		if p := recover(); p != nil {
			log.Printf("⚠️ aum: tool %s panicked (workspace %d, execution %d): %v", tool.Name, actor.WorkspaceID, exec.ID, p)
			f = Finish{Status: StatusFailed, Error: msgInternal, Retryable: false}
		}
	}()
	out, err := tool.Run(rctx, actor, input)
	if err == nil && rctx.Err() != nil {
		err = rctx.Err()
	}
	if err != nil {
		var fail *Failure
		switch {
		case errors.As(err, &fail):
			return Finish{Status: StatusFailed, Error: fail.Message, Retryable: fail.Retryable}
		case errors.Is(err, context.DeadlineExceeded):
			return Finish{Status: StatusFailed, Error: msgTimedOut}
		default:
			log.Printf("⚠️ aum: tool %s failed (workspace %d, execution %d): %v", tool.Name, actor.WorkspaceID, exec.ID, err)
			return Finish{Status: StatusFailed, Error: msgInternal, Retryable: tool.Rerunnable}
		}
	}
	if !json.Valid(out) {
		log.Printf("⚠️ aum: tool %s returned invalid JSON (workspace %d, execution %d)", tool.Name, actor.WorkspaceID, exec.ID)
		return Finish{Status: StatusFailed, Error: msgInternal}
	}
	f = Finish{Status: StatusSucceeded, Output: out, Verified: tool.Verify == nil && tool.Tier == TierRead}
	if tool.Verify != nil {
		if err := tool.Verify(rctx, actor, out); err != nil {
			// Something may exist, but we cannot show that it does: say
			// so instead of reporting success.
			log.Printf("⚠️ aum: tool %s result not verified (workspace %d, execution %d): %v", tool.Name, actor.WorkspaceID, exec.ID, err)
			return Finish{Status: StatusFailed, Output: out, Error: msgUnverified}
		}
		f.Verified = true
	}
	f.Evidence = noted.list()
	return f
}

// cancel stops a running request. The person who asked, or an owner or
// admin, may cancel. A finished request is returned unchanged.
func (e *Executor) cancel(ctx context.Context, actor Actor, key string) (Result, error) {
	if !validKey(key) {
		return Result{}, ErrBadKey
	}
	actor, _, err := e.member(ctx, actor, "", e.now())
	if err != nil {
		return Result{}, err
	}
	exec, err := e.Store.Get(ctx, actor.WorkspaceID, key)
	if err != nil {
		return Result{}, err
	}
	if actor.Role == RoleSpecialist && exec.RequestedBy != actor.UserID {
		return Result{}, ErrNotFound
	}
	// Someone else's key answers as a key that does not exist, so a denial
	// does not reveal that it is there.
	if exec.RequestedBy != actor.UserID && actor.Role != domain.RoleOwner && actor.Role != domain.RoleAdmin {
		return Result{}, ErrNotFound
	}
	exec, err = e.Store.Cancel(ctx, actor.WorkspaceID, actor.UserID, key)
	if err != nil {
		return Result{}, err
	}
	return result(exec), nil
}

// Status returns a request's stored state, in the actor's workspace only.
func (e *Executor) Status(ctx context.Context, actor Actor, key string) (Result, error) {
	if !validKey(key) {
		return Result{}, ErrBadKey
	}
	actor, _, err := e.member(ctx, actor, "", e.now())
	if err != nil {
		return Result{}, err
	}
	exec, err := e.Store.Get(ctx, actor.WorkspaceID, key)
	if err != nil {
		return Result{}, err
	}
	// A specialist sees only their own requests. A member sees their own;
	// an owner or admin sees any in the workspace. Anyone else gets the
	// answer given for a key that does not exist.
	if actor.Role == RoleSpecialist && exec.RequestedBy != actor.UserID {
		return Result{}, ErrNotFound
	}
	if exec.RequestedBy != actor.UserID && actor.Role != domain.RoleOwner && actor.Role != domain.RoleAdmin {
		return Result{}, ErrNotFound
	}
	return result(exec), nil
}

// dispatch is the policy every run passes, read fresh from the database
// each time and never from the session or the model:
//
//  1. membership (#910): the role comes from workspace_members; someone who
//     is not a member needs a live, unexpired owner's grant naming tool;
//  2. role (#911): a member's role must satisfy the tool's Authorize; a
//     specialist may run only tools that accept specialists;
//  3. plan (#911): the business's plan must include Aum now.
//
// Replays of a stored result pass it too, so a refused person cannot read
// a result back through Execute. Status and Cancel check membership only,
// so a business whose plan ended can still see and stop its own work.
// It returns the actor with the database's role and the business's currency, and the grant's ID for a
// specialist (0 for a member).
func (e *Executor) dispatch(ctx context.Context, actor Actor, tool Tool, now time.Time) (Actor, int64, error) {
	actor, grant, err := e.member(ctx, actor, tool.Name, now)
	if err != nil {
		return Actor{}, 0, err
	}
	if grant > 0 {
		// A specialist: the owner's grant named this tool, and the tool
		// must accept specialists. Role checks meant for members don't apply.
		if !tool.Specialists {
			return Actor{}, 0, ErrDenied
		}
	} else if err := tool.Authorize(ctx, actor); err != nil {
		return Actor{}, 0, ErrDenied
	}
	if err := e.entitled(ctx, actor.WorkspaceID); err != nil {
		return Actor{}, 0, err
	}
	// The tool answers in the workspace's own currency, whoever asked and
	// from wherever: a session, an objective or a schedule (#1342).
	if actor.Business, err = e.Store.Business(ctx, actor.WorkspaceID); err != nil {
		return Actor{}, 0, fmt.Errorf("aum: reading the business's currency: %w", err)
	}
	return actor, grant, nil
}

// entitled checks the business's plan includes Aum now. It fails closed: no
// plan check configured refuses, and a failed lookup is an error, never an
// allowance.
func (e *Executor) entitled(ctx context.Context, workspaceID int) error {
	if e.Plans == nil {
		return ErrNotEntitled
	}
	ok, err := e.Plans.AllowsAum(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("aum: checking the plan: %w", err)
	}
	if !ok {
		return ErrNotEntitled
	}
	return nil
}

// member checks the actor against the database and takes the role from
// there, so a removed member or a demoted admin is refused even with an
// older session. Someone who is not a member may act only under a live
// grant from the owner naming tool (any live grant when tool is ""); they
// get RoleSpecialist and the grant's ID.
func (e *Executor) member(ctx context.Context, actor Actor, tool string, now time.Time) (Actor, int64, error) {
	if actor.WorkspaceID <= 0 || actor.UserID <= 0 {
		return Actor{}, 0, ErrDenied
	}
	role, err := e.Store.MemberRole(ctx, actor.WorkspaceID, actor.UserID)
	if err != nil {
		return Actor{}, 0, err
	}
	if role != "" {
		actor.Role = role
		return actor, 0, nil
	}
	grant, err := e.Store.Access(ctx, actor.WorkspaceID, actor.UserID, tool, now)
	if err != nil {
		return Actor{}, 0, err
	}
	if grant <= 0 {
		if tool != "" {
			e.refused(ctx, actor, tool)
		}
		return Actor{}, 0, ErrDenied
	}
	actor.Role = RoleSpecialist
	return actor, grant, nil
}

// refusalLog is a Store that keeps refusals on a grant's audit trail.
type refusalLog interface {
	Refused(ctx context.Context, workspaceID, userID int, tool string) error
}

// refused records that someone who is not a member was turned away from
// tool because no live grant names it (#914): a revoked or expired grant
// shows each request it stopped. Failing to record it leaves the refusal
// standing.
func (e *Executor) refused(ctx context.Context, actor Actor, tool string) {
	r, ok := e.Store.(refusalLog)
	if !ok {
		return
	}
	if err := r.Refused(context.WithoutCancel(ctx), actor.WorkspaceID, actor.UserID, tool); err != nil {
		log.Printf("⚠️ aum: recording a refused %s (workspace %d): %v", tool, actor.WorkspaceID, err)
	}
}

func (e *Executor) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func result(x Execution) Result {
	return Result{
		ExecutionID: x.ID, Tool: x.Tool, Status: x.Status, Output: x.Output, Error: x.Error,
		Retryable: x.Retryable, Verified: x.Verified, Evidence: x.Evidence, Attempts: x.Attempts,
	}
}

// validKey accepts 8 to 128 printable ASCII characters without spaces.
func validKey(k string) bool {
	if len(k) < 8 || len(k) > 128 {
		return false
	}
	return !strings.ContainsFunc(k, func(r rune) bool { return r > unicode.MaxASCII || !unicode.IsPrint(r) || r == ' ' })
}

// canonical checks input is one JSON object within MaxInput and returns
// it compacted, so the same request always hashes the same.
func canonical(input json.RawMessage) (json.RawMessage, error) {
	if len(input) == 0 || len(input) > MaxInput {
		return nil, ErrBadInput
	}
	var probe map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(input))
	if err := dec.Decode(&probe); err != nil || dec.More() || probe == nil {
		return nil, ErrBadInput
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, input); err != nil {
		return nil, ErrBadInput
	}
	return buf.Bytes(), nil
}

func inputHash(tool string, canon json.RawMessage) string {
	h := sha256.New()
	h.Write([]byte(tool))
	h.Write([]byte{0})
	h.Write(canon)
	return hex.EncodeToString(h.Sum(nil))
}
