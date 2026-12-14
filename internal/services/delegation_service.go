package services

import (
	"context"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	moneypkg "aumkeeper/internal/money"
	"aumkeeper/internal/repository"
)

// Delegation is the owner's side of standing delegation (#695): setting,
// revoking and pausing what Aum may do on its own. Every method needs a
// signed-in owner account (not a store PIN session), and the store checks
// the owner's membership again in the same transaction. Aum itself only
// sees assistant.DelegationLedger, which cannot change policies.
type Delegation struct {
	Store *repository.Delegations
	Now   func() time.Time
}

// PolicyForm is a policy as the owner types it: dollars as text such as
// "25" or "$25.00", and a lifetime in days.
type PolicyForm struct {
	Kind      string
	Scope     string
	PerAction string
	Budget    string
	Period    string
	Days      int
}

func (s *Delegation) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func ownerOf(acct domain.Account) (ws, user int, err error) {
	if acct.IsStore() || acct.Workspace == nil || acct.Role != domain.RoleOwner || acct.User.ID <= 0 {
		return 0, 0, repository.ErrNotOwner
	}
	return acct.Workspace.ID, acct.User.ID, nil
}

// SetPolicy stores the owner's policy, replacing any live one for the same
// kind and scope.
func (s *Delegation) SetPolicy(ctx context.Context, acct domain.Account, f PolicyForm) (repository.DelegationPolicy, error) {
	ws, user, err := ownerOf(acct)
	if err != nil {
		return repository.DelegationPolicy{}, err
	}
	kind := strings.ToLower(strings.TrimSpace(f.Kind))
	if domain.IsHighAuthority(kind) {
		return repository.DelegationPolicy{}, repository.ErrHighAuthority
	}
	per, err1 := moneypkg.Parse(f.PerAction)
	budget, err2 := moneypkg.Parse(f.Budget)
	if err1 != nil || err2 != nil || f.Days < 1 || f.Days > 366 {
		return repository.DelegationPolicy{}, ErrInvalidInput
	}
	now := s.now()
	return s.Store.CreatePolicy(ctx, ws, user, repository.DelegationPolicyInput{
		Kind:           kind,
		Scope:          strings.TrimSpace(f.Scope),
		PerActionLimit: per,
		Budget:         budget,
		Period:         f.Period,
		ExpiresAt:      now.Add(time.Duration(f.Days) * 24 * time.Hour),
	}, now)
}

// Revoke ends a policy at once.
func (s *Delegation) Revoke(ctx context.Context, acct domain.Account, policyID int) error {
	ws, user, err := ownerOf(acct)
	if err != nil {
		return err
	}
	return s.Store.RevokePolicy(ctx, ws, user, policyID, s.now())
}

// Pause stops all delegation for the workspace until Resume.
func (s *Delegation) Pause(ctx context.Context, acct domain.Account) error {
	ws, user, err := ownerOf(acct)
	if err != nil {
		return err
	}
	return s.Store.SetPaused(ctx, ws, user, true, s.now())
}

// Resume lifts the emergency pause.
func (s *Delegation) Resume(ctx context.Context, acct domain.Account) error {
	ws, user, err := ownerOf(acct)
	if err != nil {
		return err
	}
	return s.Store.SetPaused(ctx, ws, user, false, s.now())
}

// Policies lists the workspace's policies, newest first.
func (s *Delegation) Policies(ctx context.Context, acct domain.Account) ([]repository.DelegationPolicy, error) {
	ws, user, err := ownerOf(acct)
	if err != nil {
		return nil, err
	}
	return s.Store.Policies(ctx, ws, user)
}

// Decisions lists the workspace's recent decisions, newest first.
func (s *Delegation) Decisions(ctx context.Context, acct domain.Account, limit int) ([]repository.DelegationDecision, error) {
	ws, user, err := ownerOf(acct)
	if err != nil {
		return nil, err
	}
	return s.Store.Decisions(ctx, ws, user, limit)
}
