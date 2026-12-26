package handlers

import (
	"context"
	"errors"
	"html"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

type accountKey struct{}

// WithAccount returns a context carrying the signed-in account.
func WithAccount(ctx context.Context, acct domain.Account) context.Context {
	zone := ""
	if acct.Workspace != nil {
		zone = acct.Workspace.TimeZone
	}
	ctx = domain.WithAuditActor(ctx, domain.AuditActor{UserID: acct.User.ID})
	if acct.Workspace != nil {
		// Model calls made for this request count against this business's
		// AI allowance (#905).
		ctx = aispend.WithWorkspace(ctx, *acct.Workspace)
		ctx = config.WithBusinessCountry(ctx, acct.Workspace.Country)
	}
	return config.WithBusinessLocation(context.WithValue(ctx, accountKey{}, acct), zone)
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
	return requireWorkspace(svc, workspaceRequired, next)
}

// RequireSignedIn is RequireWorkspace for pages about the person rather than
// a business, such as Aum Influencer registration (#1209): any signed-in
// person is let through, with a nil Workspace when they have no business.
// Sessions, the second factor and a business's two-factor requirement are
// checked exactly as RequireWorkspace checks them. It admits nobody to any
// business's data: mount only handlers that read and write the signed-in
// person's own rows.
func RequireSignedIn(svc *services.OnboardingService, next http.Handler) http.Handler {
	return requireWorkspace(svc, workspaceOptional, next)
}

// RequireWorkspaceOrPlatformAdmin is RequireWorkspace for AumKeeper's own
// staff pages (/admin and below). The one difference: a signed-in platform
// admin (Account.PlatformAdmin, from ADMIN_EMAILS) who has no business is
// let through with a nil Workspace instead of being sent to set one up, so
// an administrator account needs no business of its own (#889). Everyone
// else is treated exactly as RequireWorkspace treats them.
//
// It admits nobody to anything by itself: each staff handler still checks
// the email on every request and answers 404 to the rest. Mount only
// handlers that work without a workspace behind it.
func RequireWorkspaceOrPlatformAdmin(svc *services.OnboardingService, next http.Handler) http.Handler {
	return requireWorkspace(svc, workspaceOrPlatformAdmin, next)
}

// workspaceRule is who requireWorkspace lets through without a business.
type workspaceRule int

const (
	workspaceRequired        workspaceRule = iota // nobody: set one up first
	workspaceOrPlatformAdmin                      // platform admins only (#889)
	workspaceOptional                             // anyone signed in (#1209)
)

func requireWorkspace(svc *services.OnboardingService, rule workspaceRule, next http.Handler) http.Handler {
	if svc == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A PIN sign-in on a store device, already checked and limited to
		// store routes by StoreSessions.
		if store, ok := storeAccountFrom(r); ok {
			w.Header().Set("Cache-Control", "private, no-store")
			if store.Workspace == nil {
				next.ServeHTTP(w, r)
				return
			}
			boundToSession(w, r, store.Workspace.ID, func() { next.ServeHTTP(w, r) })
			return
		}
		c, err := r.Cookie(SessionCookie)
		if err != nil {
			sendToSignIn(w, r)
			return
		}
		acct, err := svc.Account(r.Context(), c.Value)
		if errors.Is(err, services.ErrSecondFactorNeeded) {
			// The email link was used; the authenticator code is next.
			http.Redirect(w, r, TwoFactorCodePath, http.StatusSeeOther)
			return
		}
		if errors.Is(err, services.ErrNotSignedIn) {
			sendToSignIn(w, r)
			return
		}
		if err != nil {
			// The database is down or slow, not the session. Sending the
			// user to sign in would fail too and look like they were
			// logged out; say what happened and keep the session.
			log.Println("❌ session lookup error:", err)
			serviceUnavailable(w, r)
			return
		}
		if acct.Workspace == nil && rule != workspaceOptional && !(rule == workspaceOrPlatformAdmin && acct.PlatformAdmin) {
			// No business yet: workspace setup, or the staff pages for
			// AumKeeper staff who have no business of their own.
			http.Redirect(w, r, nextStep(acct), http.StatusSeeOther)
			return
		}
		// The business requires two-factor of its owner, admins and accountants (#468):
		// until this person sets it up, only the setup pages open.
		if acct.NeedsTwoFactorSetup() && !twoFactorSetupExempt(r.URL.Path) {
			w.Header().Set("Cache-Control", "private, no-store")
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				http.Redirect(w, r, TwoFactorSettingsPath, http.StatusSeeOther)
				return
			}
			formProblem(w, r, http.StatusForbidden, "Set up two-factor sign-in first",
				"Your business requires two-factor sign-in. Set it up at "+TwoFactorSettingsPath+" first. Nothing was saved.")
			return
		}
		// An accountant opens only accountantRoutes (#1537), and a role this
		// release doesn't know opens nothing. A new route is closed to both.
		if !roleMayOpen(r, acct) {
			refuseRole(w, r, acct)
			return
		}
		// Keep regularly used sessions alive (writes about once a month).
		if err := svc.RenewSession(r.Context(), c.Value); err != nil {
			log.Println("⚠️ session renew error:", err)
		}
		// Pages with staff data must not be cached by shared caches or
		// kept after sign-out.
		w.Header().Set("Cache-Control", "private, no-store")
		// A page rendered for another business saves nothing here (#841).
		// Staff with no business are bound to none (0).
		business := 0
		if acct.Workspace != nil {
			business = acct.Workspace.ID
		}
		boundToSession(w, r, business, func() {
			next.ServeHTTP(w, r.WithContext(WithAccount(r.Context(), acct)))
		})
	})
}

// now is the clock for subscription checks; tests replace it.
var now = time.Now

// RequireWritable lets reads through always, but blocks saving (any request
// other than GET or HEAD) for a workspace whose subscription is read-only:
// its trial has ended or it was canceled. The user is sent to the
// dashboard, which explains why. Requests with no account in the context
// (local mode, no database) pass through. Use inside RequireWorkspace.
func RequireWritable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		acct, ok := AccountFrom(r.Context())
		if ok && acct.Workspace != nil && !acct.Workspace.Subscription.CanWrite(now()) {
			log.Printf("🔒 write blocked: workspace=%d status=%s path=%s",
				acct.Workspace.ID, acct.Workspace.Subscription.Status, r.URL.Path)
			http.Redirect(w, r, "/dashboard?plan=ended", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// serviceUnavailable answers 503 with a short page asking the user to retry.
// It needs no database or templates, so it works during an outage.
// After a form it links back to the form's page: reloading would send the
// form again, at an address that may only take forms.
func serviceUnavailable(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Retry-After", "30")
	w.WriteHeader(http.StatusServiceUnavailable)
	page := unavailablePage
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		page = strings.Replace(page, unavailableReload,
			`If you were saving something, check whether it is there before you save it again. <a href="`+html.EscapeString(formPage(r))+`">Open the page again</a>`, 1)
	}
	_, _ = w.Write([]byte(page))
}

// unavailableReload is the part of unavailablePage that a form replaces.
const unavailableReload = `<a href="">Reload this page</a>`

const unavailablePage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>AumKeeper is briefly unavailable</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem;color:#0b0c0e;border-top:3px solid #b0262f}a{color:#1e3a8a}</style>
</head><body>
<h1>We'll be right back</h1>
<p>AumKeeper can't reach your business data right now. Everything you already saved is safe, and you are still signed in.</p>
<p>Please try again in a minute. <a href="">Reload this page</a></p>
</body></html>
`
