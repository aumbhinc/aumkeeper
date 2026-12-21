package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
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
			for _, path := range []string{"/admin", "/admin/businesses.csv", "/admin/users", "/admin/stores/live.json"} {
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

// TestAdminLiveStores (#1198): staff get every live store's address and last
// change as JSON, and nothing else: no owner, contact or business details.
func TestAdminLiveStores(t *testing.T) {
	billing := services.NewBillingService(nil, nil, services.BillingConfig{AdminEmails: []string{"platform@example.test"}})
	admin := NewAdminHandler(nil, services.NewAdminService(nil, nil), billing, nil)
	when := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
	admin.LiveStores = func(context.Context) ([]repository.LiveStore, error) {
		return []repository.LiveStore{{Slug: "harbor-glass", Updated: when}}, nil
	}
	req := httptest.NewRequest(http.MethodGet, "/admin/stores/live.json", nil)
	req = req.WithContext(WithAccount(req.Context(), domain.Account{User: domain.User{ID: 9, Email: "platform@example.test"}}))
	w := httptest.NewRecorder()
	admin.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, cache %q", w.Code, w.Header().Get("Cache-Control"))
	}
	var rows []map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["slug"] != "harbor-glass" || rows[0]["updated_at"] != "2026-12-20T21:00:00Z" || len(rows[0]) != 2 {
		t.Fatalf("rows = %v", rows)
	}
}
