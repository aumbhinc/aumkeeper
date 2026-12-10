package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

func TestTenantRolesCannotAccessPlatformAdmin(t *testing.T) {
	billing := services.NewBillingService(nil, nil, services.BillingConfig{
		AdminEmails: []string{"platform@example.test"},
	})
	admin := NewAdminHandler(nil, services.NewAdminService(nil, nil), billing, nil)
	for _, role := range []string{domain.RoleOwner, domain.RoleAdmin, domain.RoleMember} {
		t.Run(role, func(t *testing.T) {
			acct := domain.Account{
				User:      domain.User{ID: 1, Email: "tenant@example.test"},
				Workspace: &domain.Workspace{ID: 1},
				Role:      role,
			}
			for _, path := range []string{"/admin", "/admin/businesses.csv", "/admin/users"} {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req = req.WithContext(WithAccount(req.Context(), acct))
				w := httptest.NewRecorder()
				admin.ServeHTTP(w, req)
				if w.Code != http.StatusNotFound {
					t.Errorf("%s: status = %d, want 404", path, w.Code)
				}
			}
		})
	}
}
