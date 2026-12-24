package main

import (
	"context"
	"net/http"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
)

// sessionAccounts resolves a signed-in session to its account.
type sessionAccounts interface {
	Account(ctx context.Context, session string) (domain.Account, error)
}

// storeOwnerCheck decides whether a storefront visitor is that store's own
// signed-in owner, so the page can offer "Edit my website" (#1223) and Edit
// Mode (#1225, the CanEditDirect capability). It fails
// closed: no session cookie (customers, custom domains), a session waiting
// for its second factor, a store PIN sign-in, an admin or member, another
// business, or any lookup error all return false. Store Studio edits the
// session's own business, so the link is shown only when that business is
// the store being viewed.
func storeOwnerCheck(accounts sessionAccounts) handlers.StoreOwnerCheck {
	return func(r *http.Request, workspaceID int) bool {
		if accounts == nil || workspaceID == 0 {
			return false
		}
		c, err := r.Cookie(handlers.SessionCookie)
		if err != nil || c.Value == "" {
			return false
		}
		acct, err := accounts.Account(r.Context(), c.Value)
		if err != nil {
			return false
		}
		return !acct.SecondFactorPending && !acct.IsStore() &&
			domain.CanEditDirect(acct.Role) &&
			acct.Workspace != nil && acct.Workspace.ID == workspaceID
	}
}
