package domain

import "testing"

// Only an owner may edit the store in place (#1225).
func TestCanEditDirectOwnerOnly(t *testing.T) {
	for role, want := range map[string]bool{RoleOwner: true, RoleAdmin: false, RoleMember: false, "": false, "store": false} {
		if got := CanEditDirect(role); got != want {
			t.Errorf("CanEditDirect(%q) = %v, want %v", role, got, want)
		}
	}
}
