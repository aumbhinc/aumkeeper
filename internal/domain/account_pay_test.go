package domain

import "testing"

func TestCanManagePay(t *testing.T) {
	ws := &Workspace{}
	cases := []struct {
		name string
		acct Account
		want bool
	}{
		{"owner", Account{Role: RoleOwner, Workspace: ws}, true},
		{"admin", Account{Role: RoleAdmin, Workspace: ws}, true},
		{"member", Account{Role: RoleMember, Workspace: ws}, false},
		{"no workspace", Account{Role: RoleOwner}, false},
		{"store PIN sign-in", Account{StoreStaffID: 7, Workspace: ws}, false},
	}
	for _, c := range cases {
		if got := c.acct.CanManagePay(); got != c.want {
			t.Errorf("%s: CanManagePay() = %v, want %v", c.name, got, c.want)
		}
	}
}
