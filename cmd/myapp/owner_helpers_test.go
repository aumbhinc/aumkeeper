package main

import (
	"net/http"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
)

// asOwner signs a test request in as a workspace owner, as the protect
// wrapper does in production. Pages behind it refuse anonymous requests.
func asOwner(r *http.Request) *http.Request {
	acct := domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 1}}
	return r.WithContext(handlers.WithAccount(r.Context(), acct))
}
