package assistant

import (
	"testing"

	"aumkeeper/internal/domain"
)

func TestActionPolicyCheck(t *testing.T) {
	p := ActionPolicy{WorkspaceID: 7, MaxSpendCents: 100, AllowedActions: map[string]bool{"purchase": true}}
	owner := Actor{WorkspaceID: 7, UserID: 1, Role: domain.RoleOwner}
	for _, tc := range []struct {
		actor  Actor
		action string
		spend  int64
	}{
		{Actor{}, "purchase", 0},
		{Actor{WorkspaceID: 8, UserID: 1, Role: domain.RoleOwner}, "purchase", 0},
		{Actor{WorkspaceID: 7, UserID: 2, Role: domain.RoleMember}, "purchase", 0},
		{owner, "unknown", 0},
		{owner, "purchase", -1},
		{owner, "purchase", 101},
	} {
		if err := p.Check(tc.actor, tc.action, tc.spend); err == nil {
			t.Fatal("expected policy rejection")
		}
	}
	if err := p.Check(owner, "purchase", 100); err != nil {
		t.Fatal(err)
	}
	if err := (ActionPolicy{}).Check(owner, "purchase", 0); err == nil {
		t.Fatal("expected empty policy rejection")
	}
}
