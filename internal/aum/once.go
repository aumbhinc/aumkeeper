package aum

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"strconv"
	"time"
)

// Claim names for Once: a model call made before any registered tool runs
// (#1577). They are not in the registry, so no request can run them.
const (
	claimCommand = "assistant_command"
	claimPlan    = "session_plan"
)

// OnceCommand runs fn once for the actor's command bar submission.
func (e *Executor) OnceCommand(ctx context.Context, actor Actor, key string, input json.RawMessage, lease time.Duration,
	fn func(context.Context) (json.RawMessage, error)) (Result, error) {
	return e.once(ctx, actor, claimCommand, key, input, lease, fn)
}

// once runs fn at most once for actor's key, on the same durable record and
// lease as a tool run, so it holds across app machines and restarts:
//
//   - a second request while fn runs gets ErrInProgress;
//   - a later one gets the stored output, with Replayed set;
//   - a failure, or a run cut off past its lease, may be run again;
//   - the same key with another input is ErrKeyReused.
//
// The record is kept under a key made from the person and their key, so
// another person's or business's same key is a different record. fn is not
// cancelled when the client goes away: what it paid for is kept for the
// retry. lease bounds it instead. fn must have no side effect that makes
// running it again unsafe after a failure.
func (e *Executor) once(ctx context.Context, actor Actor, name, key string, input json.RawMessage, lease time.Duration,
	fn func(context.Context) (json.RawMessage, error)) (Result, error) {
	if !validKey(key) {
		return Result{}, ErrBadKey
	}
	tool := Tool{Name: name, Tier: TierRead, Rerunnable: true,
		Authorize: func(context.Context, Actor) error { return nil },
		Run:       func(ctx context.Context, _ Actor, _ json.RawMessage) (json.RawMessage, error) { return fn(ctx) },
	}
	now := e.now()
	actor, grant, err := e.dispatch(ctx, actor, tool, now)
	if err != nil {
		e.recordRefusal(ctx, actor, RefusedRun, name, err)
		return Result{}, err
	}
	canon, err := canonical(input)
	if err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256([]byte(name + "\x00" + strconv.Itoa(actor.UserID) + "\x00" + key))
	exec, run, err := e.Store.Begin(ctx, Start{
		WorkspaceID: actor.WorkspaceID, ActorID: actor.UserID, Tool: name, Key: "once-" + hex.EncodeToString(sum[:]),
		InputHash: inputHash(name, canon), Input: canon, Rerunnable: true,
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
	f := e.run(context.WithoutCancel(ctx), tool, actor, exec, canon, lease)
	if f.Status == StatusFailed {
		f.Retryable = true
	}
	done, err := e.Store.Finish(context.WithoutCancel(ctx), actor.WorkspaceID, exec.ID, exec.Attempts, f)
	if err != nil {
		log.Printf("⚠️ aum: keeping %s (workspace %d): %v", name, actor.WorkspaceID, err)
		return Result{}, err
	}
	return result(done), nil
}
