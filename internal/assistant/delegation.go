package assistant

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// DelegationLedger is what Aum may consult about standing delegation
// (#695); repository.Delegations implements it. It deliberately has no way
// to create, widen, revoke or resume a policy: those are owner-only
// methods reached from authenticated owner requests (services.Delegation),
// so nothing a model says can grant itself authority.
type DelegationLedger interface {
	Decide(ctx context.Context, ws, userID int, req repository.DelegationRequest, now time.Time) (repository.DelegationDecision, error)
	Record(ctx context.Context, ws, userID int, req repository.DelegationRequest, outcome, reason string) (repository.DelegationDecision, error)
}

// Authorize decides whether Aum may carry out req on its own. It is the
// preflight in front of any autonomous write:
//
//  1. high-authority kinds (domain.HighAuthorityKinds) always escalate;
//  2. the static preflight (Check) must pass, or the request is denied;
//  3. the workspace's owner-set policy must cover it, which also spends
//     its budget atomically and idempotently per req.RequestKey.
//
// Every outcome is recorded. Anything but an allowed decision means the
// action goes through the usual owner approval, unchanged. Errors fail
// closed: the returned decision is never allowed.
//
// actor comes from the authenticated session; req.Amount and req.Scope
// from server records, never from model output. A replayed request key is
// never Allowed(); see repository.DelegationRequest for key semantics.
func (p ActionPolicy) Authorize(ctx context.Context, ledger DelegationLedger, actor Actor, req repository.DelegationRequest, now time.Time) (repository.DelegationDecision, error) {
	if ledger == nil || actor.WorkspaceID <= 0 {
		return repository.DelegationDecision{}, errors.New("assistant: delegation unavailable")
	}
	if err := ctx.Err(); err != nil {
		return repository.DelegationDecision{}, err
	}
	if domain.IsHighAuthority(req.Kind) {
		return notAllowed(ledger.Record(ctx, actor.WorkspaceID, actor.UserID, req, domain.DelegationEscalated, repository.DelegationReasonHighAuthority))
	}
	if err := p.Check(actor, req.Kind, int64(req.Amount)); err != nil {
		return notAllowed(ledger.Record(ctx, actor.WorkspaceID, actor.UserID, req, domain.DelegationDenied, repository.DelegationReasonPreflightError))
	}
	d, err := ledger.Decide(ctx, actor.WorkspaceID, actor.UserID, req, now)
	if err != nil {
		return repository.DelegationDecision{}, err
	}
	return d, nil
}

// notAllowed guarantees a pre-policy outcome (high authority, failed
// static preflight) can never come back as an allowance, whatever the
// ledger returns.
func notAllowed(d repository.DelegationDecision, err error) (repository.DelegationDecision, error) {
	if err != nil {
		return repository.DelegationDecision{}, err
	}
	if d.Outcome == domain.DelegationAllowed {
		return repository.DelegationDecision{}, errors.New("assistant: preflight refused an action the ledger reported allowed")
	}
	return d, nil
}
