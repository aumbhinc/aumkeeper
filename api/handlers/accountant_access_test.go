package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/domain"
)

// #1537: accountants open only what is listed, unknown roles nothing, and
// nobody else is affected. TestAccountantRoutes in cmd/myapp tries the real
// routes.
func TestRoleMayOpen(t *testing.T) {
	ws := &domain.Workspace{ID: 1}
	may := func(role string, allowed bool, method, path string) bool {
		return roleMayOpen(httptest.NewRequest(method, path, nil), domain.Account{Workspace: ws, Role: role, FinanceAllowed: allowed})
	}
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/ledger?format=csv", true},
		{http.MethodHead, "/ledger", true},
		{http.MethodPost, "/ledger", false},
		{http.MethodPost, "/ledger/1/delete", false},
		{http.MethodGet, "/invoices/7.pdf", true},
		{http.MethodGet, "/invoices/7.pdf/x", false},
		{http.MethodGet, "/invoices/x/7.pdf", false},
		{http.MethodPost, "/settings/business", false},
		{http.MethodPost, "/account/two-factor/require", false},
		{http.MethodGet, "/data/export.zip", false},
		{http.MethodGet, "/a-page-added-later", false},
	} {
		if got := may(domain.RoleAccountant, false, c.method, c.path); got != c.want {
			t.Errorf("accountant %s %s: %v", c.method, c.path, got)
		}
		for _, role := range []string{domain.RoleOwner, domain.RoleAdmin, domain.RoleMember} {
			if !may(role, false, c.method, c.path) {
				t.Errorf("%s %s %s is no longer left to its handler", role, c.method, c.path)
			}
		}
		for _, role := range []string{"", "auditor", "Accountant"} {
			if may(role, true, c.method, c.path) {
				t.Errorf("unknown role %q may %s %s", role, c.method, c.path)
			}
		}
	}
	if !may(domain.RoleAccountant, true, http.MethodPost, "/settings/business") || may(domain.RoleAccountant, true, http.MethodPost, "/settings/business/access") {
		t.Error("an owner's permission should open saving the settings, and nothing else")
	}
}
