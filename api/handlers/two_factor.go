package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// TwoFactorSettingsPath is where people set up two-factor sign-in (#468).
const TwoFactorSettingsPath = "/account/two-factor"

// TwoFactorCodePath is where a session waiting for a code enters it.
const TwoFactorCodePath = "/auth/two-factor"

// showSecondFactor serves GET /auth/two-factor: the code page for a
// session that has used its email link and waits for an authenticator code.
func (h *OnboardingHandler) showSecondFactor(w http.ResponseWriter, r *http.Request) {
	h.secondFactor(w, r, false)
}

// checkSecondFactor serves POST /auth/two-factor.
func (h *OnboardingHandler) checkSecondFactor(w http.ResponseWriter, r *http.Request) {
	h.secondFactor(w, r, true)
}

func (h *OnboardingHandler) secondFactor(w http.ResponseWriter, r *http.Request, post bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "strict-origin")
	if h.Service == nil || h.TwoFactor == nil {
		http.Error(w, "DB not configured", http.StatusServiceUnavailable)
		return
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		homeWith(w, r, "signin")
		return
	}
	if _, _, err := h.TwoFactor.Pending(r.Context(), c.Value); err != nil {
		if !errors.Is(err, services.ErrNotSignedIn) {
			log.Println("❌ two-factor session lookup:", err)
			serviceUnavailable(w, r)
			return
		}
		// Not waiting for a code: signed in already, or not at all.
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	view := render.TwoFactorView{}
	status := http.StatusOK
	if post {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		signOut := func() error { return h.Service.SignOut(r.Context(), c.Value) }
		left, err := h.TwoFactor.CompleteSignIn(r.Context(), c.Value, r.PostFormValue("code"), signOut)
		switch {
		case err == nil:
			log.Printf("🔑 second factor accepted")
			http.Redirect(w, r, signedInDestination(w, r, "/dashboard"), http.StatusSeeOther)
			return
		case errors.Is(err, services.ErrTooManyTries):
			clearSessionCookie(w, h.secureCookies())
			homeWith(w, r, "signin")
			return
		case errors.Is(err, services.ErrWrongCode):
			view.Error = fmt.Sprintf("That code didn't match. %d %s left before you need a new sign-in link.", left, pluralWord(left, "try", "tries"))
			view.TriesLeft = left
			status = http.StatusUnprocessableEntity
		default:
			log.Println("❌ two-factor check:", err)
			serviceUnavailable(w, r)
			return
		}
	}
	h.Renderer.RenderStatus(w, status, "auth_two_factor", &render.RenderData{
		Title: "Enter your sign-in code", Page: "auth", TwoFactor: view,
	})
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func clearSessionCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
}

// TwoFactorHandler serves the settings (#468), for an email sign-in:
//
//	GET  /account/two-factor                 status, or setup in progress
//	POST /account/two-factor/setup           new authenticator secret
//	POST /account/two-factor/confirm         first code turns it on
//	POST /account/two-factor/recovery-codes  new recovery codes (needs a code)
//	POST /account/two-factor/disable         turn off (needs a code)
//	POST /account/two-factor/require         owner: require it for owner and admins
type TwoFactorHandler struct {
	Renderer  *render.Renderer
	Service   *services.TwoFactorService
	Sessions  *services.OnboardingService
	SecureOff bool // non-Secure cookies, local development only
}

func (h *TwoFactorHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	// A platform admin with no business of their own (#889) protects the
	// account here too (#1118). Everyone else needs a business, as before.
	if !ok || acct.IsStore() || (acct.Workspace == nil && !acct.PlatformAdmin) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if h.Service == nil || h.Sessions == nil {
		http.Error(w, "Settings are unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		homeWith(w, r, "signin")
		return
	}
	signOut := func() error { return h.Sessions.SignOut(r.Context(), c.Value) }
	view := render.TwoFactorView{}
	ctx := r.Context()

	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		code := r.PostFormValue("code")
		var left int
		switch r.URL.Path {
		case TwoFactorSettingsPath + "/setup":
			_, err = h.Service.BeginSetup(ctx, acct.User.ID, acct.User.Email)
			if errors.Is(err, services.ErrTwoFactorOn) {
				err, view.Notice = nil, "Two-factor sign-in is already on."
			}
		case TwoFactorSettingsPath + "/confirm":
			view.RecoveryCodes, left, err = h.Service.FinishSetup(ctx, acct.User.ID, c.Value, code, signOut)
			if err == nil {
				view.Notice = "Two-factor sign-in is on. You were signed out on your other devices."
				log.Printf("🔐 user id=%d turned on two-factor sign-in", acct.User.ID)
			}
		case TwoFactorSettingsPath + "/recovery-codes":
			view.RecoveryCodes, left, err = h.Service.NewRecoveryCodes(ctx, acct.User.ID, c.Value, code, signOut)
			if err == nil {
				view.Notice = "New recovery codes are ready. The old ones no longer work."
			}
		case TwoFactorSettingsPath + "/disable":
			left, err = h.Service.Disable(ctx, acct, c.Value, code, signOut)
			if err == nil {
				view.Notice = "Two-factor sign-in is off."
				log.Printf("🔓 user id=%d turned off two-factor sign-in", acct.User.ID)
			}
		case TwoFactorSettingsPath + "/require":
			on := r.PostFormValue("on") == "1"
			err = h.Service.SetRequired(ctx, acct, on)
			if err == nil {
				acct.Workspace.RequireTwoFactor = on
				view.Notice = map[bool]string{true: "Two-factor sign-in is now required for the owner and admins.", false: "Two-factor sign-in is no longer required."}[on]
				log.Printf("🔐 workspace id=%d two-factor required=%v", acct.Workspace.ID, on)
			}
		default:
			http.NotFound(w, r)
			return
		}
		switch {
		case err == nil:
		case errors.Is(err, services.ErrTooManyTries):
			clearSessionCookie(w, !h.SecureOff)
			homeWith(w, r, "signin")
			return
		case errors.Is(err, services.ErrWrongCode):
			view.Error = fmt.Sprintf("That code didn't match. %d %s left before you are signed out.", left, pluralWord(left, "try", "tries"))
		case errors.Is(err, services.ErrNoSetup):
			view.Error = "Start the setup again."
		case errors.Is(err, services.ErrRequiredByBusiness):
			view.Error = "Your business requires two-factor sign-in, so it can't be turned off."
		case errors.Is(err, services.ErrTwoFactorOff):
			view.Error = "Turn on two-factor sign-in for yourself first."
		case errors.Is(err, services.ErrOwnerOnly):
			http.Error(w, "Only the owner can change this.", http.StatusForbidden)
			return
		default:
			log.Println("❌ two-factor settings:", err)
			serviceUnavailable(w, r)
			return
		}
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	} else if r.URL.Path != TwoFactorSettingsPath {
		http.NotFound(w, r)
		return
	}

	st, err := h.Service.Status(ctx, acct.User.ID, acct.User.Email)
	if err != nil {
		log.Println("❌ two-factor status:", err)
		serviceUnavailable(w, r)
		return
	}
	view.Enabled, view.CodesLeft = st.Enabled, st.CodesLeft
	if st.Setup != nil && view.RecoveryCodes == nil {
		view.SetupKey, view.SetupURI = st.Setup.Key, template.URL(st.Setup.URI)
	}
	acct.TwoFactorOn = st.Enabled
	if acct.Workspace != nil {
		view.Required = acct.Workspace.RequireTwoFactor && (acct.Role == domain.RoleOwner || acct.Role == domain.RoleAdmin)
		view.IsOwner = acct.Role == domain.RoleOwner
		view.BusinessRequires = acct.Workspace.RequireTwoFactor
		view.BusinessName = acct.Workspace.Name
	} else {
		// No business: nothing to require for one, and back goes to the
		// staff pages instead of a dashboard the account doesn't have.
		view.NoBusiness = true
	}
	status := http.StatusOK
	if view.Error != "" {
		status = http.StatusUnprocessableEntity
	}
	h.Renderer.RenderStatus(w, status, "account_two_factor", &render.RenderData{
		Title: "Two-factor sign-in", Description: "Protect your sign-in with an authenticator app", Page: "two-factor",
		Account: accountBar(acct), TwoFactor: view,
	})
}

// twoFactorSetupExempt is what a person whose business requires two-factor
// may still open before setting it up: the setup pages.
func twoFactorSetupExempt(path string) bool {
	return path == TwoFactorSettingsPath || strings.HasPrefix(path, TwoFactorSettingsPath+"/")
}
