package services

import (
	"context"
	"errors"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// IntroGrants reads a workspace's complimentary month (repository).
type IntroGrants interface {
	IntroGrant(ctx context.Context, workspaceID int) (domain.IntroGrant, error)
}

// EntitlementService decides what a workspace may use (#730): its plan,
// else the complimentary first month of Intelligent, else Free. Every paid
// feature asks it on the server; the page only shows the answer.
type EntitlementService struct {
	Grants IntroGrants
	Now    func() time.Time
}

func NewEntitlementService(grants IntroGrants) *EntitlementService {
	return &EntitlementService{Grants: grants, Now: time.Now}
}

// For returns the workspace's entitlement now. The subscription is the one
// already loaded with the signed-in account; the workspace ID scopes the
// grant, so one business's grant never applies to another.
func (s *EntitlementService) For(ctx context.Context, ws domain.Workspace) (domain.Entitlement, error) {
	g, err := s.Grants.IntroGrant(ctx, ws.ID)
	if err != nil {
		return domain.Entitlement{}, err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return domain.Entitle(ws.Subscription, g, now()), nil
}

// SubscriptionReader reads a workspace's plan (repository).
type SubscriptionReader interface {
	Get(ctx context.Context, workspaceID int) (domain.Subscription, error)
}

// AumPlans answers whether a workspace's plan includes Aum when there is no
// signed-in request to read it from: Aum's objective worker asks before
// every step it runs (#641). It gives the same answer RequireFeature gives a
// request, read fresh from the database each time.
type AumPlans struct {
	Subs SubscriptionReader
	Ents *EntitlementService
}

// AllowsAum reports whether the workspace may use Aum now. A workspace with
// no subscription row is treated as on the sign-up trial, as a signed-in
// request treats it. Any other error is returned, so the caller fails
// closed.
func (p AumPlans) AllowsAum(ctx context.Context, workspaceID int) (bool, error) {
	sub, err := p.Subs.Get(ctx, workspaceID)
	if errors.Is(err, repository.ErrNotFound) {
		sub = domain.Subscription{Status: domain.SubTrialing, Plan: "trial"}
	} else if err != nil {
		return false, err
	}
	ent, err := p.Ents.For(ctx, domain.Workspace{ID: workspaceID, Subscription: sub})
	if err != nil {
		return false, err
	}
	return ent.Allows(domain.FeatureAum), nil
}

// CustomDomainPlans answers whether a workspace's plan includes its own
// domain when there is no signed-in request: serving a custom domain and the
// background domain checker ask it (#1069). Like AumPlans it reads the plan
// fresh, treats a missing subscription row as the sign-up trial, and returns
// other errors so callers fail closed.
type CustomDomainPlans struct {
	Subs SubscriptionReader
	Ents *EntitlementService
}

// AllowsCustomDomain reports whether the workspace may use a custom domain now.
func (p CustomDomainPlans) AllowsCustomDomain(ctx context.Context, workspaceID int) (bool, error) {
	sub, err := p.Subs.Get(ctx, workspaceID)
	if errors.Is(err, repository.ErrNotFound) {
		sub = domain.Subscription{Status: domain.SubTrialing, Plan: "trial"}
	} else if err != nil {
		return false, err
	}
	ent, err := p.Ents.For(ctx, domain.Workspace{ID: workspaceID, Subscription: sub})
	if err != nil {
		return false, err
	}
	allowed, _ := domain.CustomDomainAllowed(ent.Tier)
	return allowed, nil
}
