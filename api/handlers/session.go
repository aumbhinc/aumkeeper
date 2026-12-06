package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

type accountKey struct{}

// WithAccount returns a context carrying the signed-in account.
func WithAccount(ctx context.Context, acct domain.Account) context.Context {
	return context.WithValue(ctx, accountKey{}, acct)
}

// AccountFrom returns the signed-in account set by RequireWorkspace.
func AccountFrom(ctx context.Context) (domain.Account, bool) {
	acct, ok := ctx.Value(accountKey{}).(domain.Account)
	return acct, ok
}

// workspaceID is the signed-in user's workspace, or 0 if there is none.
func workspaceID(r *http.Request) int {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return acct.Workspace.ID
	}
	return 0
}

// RequireWorkspace lets a request through only for a signed-in user who
// has finished onboarding, and puts their account in the request context.
// Others are sent to sign in, or to workspace setup. With no onboarding
// service (no database) it passes requests through unchanged.
func RequireWorkspace(svc *services.OnboardingService, next http.Handler) http.Handler {
	if svc == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(SessionCookie)
		if err != nil {
			homeWith(w, r, "signin")
			return
		}
		acct, err := svc.Account(r.Context(), c.Value)
		if err != nil {
			if !errors.Is(err, services.ErrNotSignedIn) {
				log.Println("❌ session lookup error:", err)
			}
			homeWith(w, r, "signin")
			return
		}
		if acct.Workspace == nil {
			http.Redirect(w, r, "/onboarding", http.StatusSeeOther)
			return
		}
		// Pages with staff data must not be cached by shared caches or
		// kept after sign-out.
		w.Header().Set("Cache-Control", "private, no-store")
		next.ServeHTTP(w, r.WithContext(WithAccount(r.Context(), acct)))
	})
}
