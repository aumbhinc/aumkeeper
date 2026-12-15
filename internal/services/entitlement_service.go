package services

import (
	"context"
	"time"

	"aumkeeper/internal/domain"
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
