package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/growth"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// SessionCookie is the name of the signed-in session cookie.
const SessionCookie = "aumkeeper_session"

// Home page messages, selected by ?err= / ?msg= codes so the page never
// echoes arbitrary query text.
var (
	homeErrors = map[string]string{
		"toomany":     "We've already sent several sign-in links to this address. Check your inbox and spam for an unused link. Hourly limits reset as requests age out; the daily limit may take up to 24 hours.",
		"email":       "Enter a valid email address.",
		"mail":        "We could not send the sign-in email. Please try again in a few minutes.",
		"busy":        "Too many sign-in requests. Please wait 15 minutes and try again.",
		"unavailable": "Sign-up is not available right now. Please try again later.",
		"signin":      "Sign in with your email to continue.",
	}
	homeNotices = map[string]string{
		"signedout": "You are signed out.",
	}
)

// OnboardingHandler serves passwordless sign-up / sign-in and workspace
// setup:
//
//	POST /auth/start        email → send a one-time sign-in link
//	GET  /auth/check-email  "check your inbox"
//	GET  /auth/verify       confirm page for the link (does not use it)
//	POST /auth/verify       use the link, start a session
//	POST /auth/logout       end the session
//	GET  /onboarding        workspace setup form
//	POST /onboarding        create the workspace
type OnboardingHandler struct {
	Renderer *render.Renderer
	Service  *services.OnboardingService // nil when no database is configured
	// BaseURL is the public origin, e.g. "https://app.example.com", used to
	// build sign-in links. Required unless Dev is set.
	BaseURL string
	// Dev allows building links from the request's Host header and
	// non-Secure cookies, for local development only.
	Dev bool
	// SignInLimit caps sign-in emails per visitor IP, so the form cannot be
	// used to send mail to many different addresses.
	SignInLimit *RateLimiter
	// NoteEntry remembers which public page a sign-up came from (#409).
	// Optional; it is skipped for visitors who asked not to be measured.
	NoteEntry func(ctx context.Context, email, entry string)
	// TaxRates saves the sales tax rate given at setup (optional; nil
	// skips it). The order service implements it.
	TaxRates interface {
		SetTaxRate(ctx context.Context, workspaceID, userID int, rate float64) error
	}
	// TwoFactor checks authenticator codes after the email link (#468).
	// Nil without a database.
	TwoFactor *services.TwoFactorService
	// BusinessSetup sends a new owner on to BusinessSetupPath (address and
	// hours, #936) after the business is created. Set where that page is
	// served (it needs the database).
	BusinessSetup bool
	// GoOnline is where the one-question setup continues (#1204): the
	// photo step of the Go Online flow. Empty sends quick setups on like
	// the full form.
	GoOnline string
}

func NewOnboardingHandler(r *render.Renderer, svc *services.OnboardingService, baseURL string, dev bool) *OnboardingHandler {
	return &OnboardingHandler{
		Renderer: r,
		Service:  svc,
		BaseURL:  strings.TrimRight(baseURL, "/"),
		Dev:      dev,

		SignInLimit: NewRateLimiter(5, 15*time.Minute),
	}
}

func (h *OnboardingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	type route struct{ method, path string }
	handlers := map[route]http.HandlerFunc{
		{http.MethodPost, "/auth/start"}:       h.start,
		{http.MethodGet, "/auth/check-email"}:  h.checkEmail,
		{http.MethodGet, "/auth/verify"}:       h.confirm,
		{http.MethodPost, "/auth/verify"}:      h.verify,
		{http.MethodPost, "/auth/logout"}:      h.logout,
		{http.MethodGet, "/onboarding"}:        h.showSetup,
		{http.MethodPost, "/onboarding"}:       h.createWorkspace,
		{http.MethodGet, "/auth/start"}:        redirectHome,
		{http.MethodGet, "/auth/logout"}:       redirectHome,
		{http.MethodHead, "/auth/check-email"}: h.checkEmail,
		{http.MethodGet, TwoFactorCodePath}:    h.showSecondFactor,
		{http.MethodPost, TwoFactorCodePath}:   h.checkSecondFactor,
	}
	if fn, ok := handlers[route{r.Method, r.URL.Path}]; ok {
		fn(w, r)
		return
	}
	for k := range handlers {
		if k.path == r.URL.Path {
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
	}
	http.NotFound(w, r)
}

func redirectHome(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func homeWith(w http.ResponseWriter, r *http.Request, errCode string) {
	http.Redirect(w, r, "/?err="+errCode, http.StatusSeeOther)
}

// start sends a sign-in link to the posted email.
func (h *OnboardingHandler) start(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		homeWith(w, r, "unavailable")
		return
	}
	linkBase, ok := h.verifyURL(r)
	if !ok {
		log.Println("❌ BASE_URL is not set; cannot build sign-in links")
		homeWith(w, r, "unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		homeWith(w, r, "email")
		return
	}
	email, err := services.NormalizeEmail(r.PostFormValue("email"))
	if err != nil {
		homeWith(w, r, "email")
		return
	}

	// Already signed in: no email needed.
	if c, err := r.Cookie(SessionCookie); err == nil {
		if acct, err := h.Service.Account(r.Context(), c.Value); err == nil {
			http.Redirect(w, r, nextStep(acct), http.StatusSeeOther)
			return
		}
	}

	if !h.SignInLimit.Allow(clientIP(r)) {
		log.Println("⚠️ sign-in rate limit hit")
		homeWith(w, r, "busy")
		return
	}

	switch err := h.Service.StartSignIn(r.Context(), email, linkBase); {
	case err == nil:
		if h.NoteEntry != nil && !growth.Declined(r) {
			h.NoteEntry(r.Context(), email, r.PostFormValue("entry"))
		}
		next := "/auth/check-email?email=" + url.QueryEscape(email)
		if r.PostFormValue("again") == "1" {
			next += "&sent=again"
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	case errors.Is(err, services.ErrInvalidEmail):
		homeWith(w, r, "email")
	case errors.Is(err, services.ErrMailUnavailable):
		homeWith(w, r, "mail")
	case errors.Is(err, services.ErrTooManyLinks):
		homeWith(w, r, "toomany")
	default:
		log.Println("❌ sign-in start error:", err)
		homeWith(w, r, "unavailable")
	}
}

func (h *OnboardingHandler) checkEmail(w http.ResponseWriter, r *http.Request) {
	email, _ := services.NormalizeEmail(r.URL.Query().Get("email"))
	h.Renderer.OK(w, "auth_check_email", &render.RenderData{
		Title: "Check your email",
		Page:  "auth",
		Auth: render.AuthView{
			Email:   email,
			MailApp: mailAppFor(email),
			Resent:  r.URL.Query().Get("sent") == "again",
		},
	})
}

// mailAppFor links to the webmail of common email providers, so people
// can jump straight to the sign-in email.
func mailAppFor(email string) render.MailApp {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return render.MailApp{}
	}
	switch strings.ToLower(email[at+1:]) {
	case "gmail.com", "googlemail.com":
		return render.MailApp{Label: "Open Gmail", URL: "https://mail.google.com/mail/u/0/#search/from%3Aaumkeeper"}
	case "outlook.com", "hotmail.com", "live.com", "msn.com":
		return render.MailApp{Label: "Open Outlook", URL: "https://outlook.live.com/mail/0/"}
	case "yahoo.com", "ymail.com", "rocketmail.com":
		return render.MailApp{Label: "Open Yahoo Mail", URL: "https://mail.yahoo.com/"}
	case "icloud.com", "me.com", "mac.com":
		return render.MailApp{Label: "Open iCloud Mail", URL: "https://www.icloud.com/mail"}
	case "aol.com":
		return render.MailApp{Label: "Open AOL Mail", URL: "https://mail.aol.com/"}
	case "proton.me", "protonmail.com", "pm.me":
		return render.MailApp{Label: "Open Proton Mail", URL: "https://mail.proton.me/"}
	}
	return render.MailApp{}
}

// confirm shows a button that uses the link. Opening the link alone does
// not sign in, because email security scanners open links before people
// do and would use up the one-time token.
func (h *OnboardingHandler) confirm(w http.ResponseWriter, r *http.Request) {
	// strict-origin keeps the token out of Referer headers sent to third
	// parties (fonts): only the origin is sent. Not no-referrer: under it
	// browsers post the form with "Origin: null", and one that sends no
	// Sec-Fetch-Site is then refused as another site (#1377). The other
	// pages with a form and a private link use it for the same reason.
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("Cache-Control", "no-store")

	token := r.URL.Query().Get("token")
	view := render.AuthView{Token: token}
	status := http.StatusOK
	if token == "" || len(token) > 64 {
		view.Token = ""
		view.Error = "This sign-in link is invalid, expired or already used."
		status = http.StatusBadRequest
	}
	h.Renderer.RenderStatus(w, status, "auth_verify", &render.RenderData{
		Title: "Sign in",
		Page:  "auth",
		Auth:  view,
	})
}

func (h *OnboardingHandler) verify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("Cache-Control", "no-store")
	if h.Service == nil {
		http.Error(w, "DB not configured", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	_ = r.ParseForm()

	session, acct, err := h.Service.CompleteSignIn(r.Context(), r.PostFormValue("token"))
	if err != nil {
		status := http.StatusBadRequest
		message := "This sign-in link is invalid, expired or already used."
		if !errors.Is(err, services.ErrLinkInvalid) {
			log.Println("❌ sign-in verify error:", err)
			status = http.StatusServiceUnavailable
			message = "We could not complete sign-in because of a temporary server problem. Check whether you are already signed in, or request a new link later."
		}
		h.Renderer.RenderStatus(w, status, "auth_verify", &render.RenderData{
			Title: "Sign in",
			Page:  "auth",
			Auth:  render.AuthView{Error: message},
		})
		return
	}

	setSessionCookie(w, session, h.secureCookies())
	if acct.SecondFactorPending {
		// Two-factor sign-in (#468): the link is used, the code comes next.
		log.Printf("🔑 user id=%d used a sign-in link, waiting for a code", acct.User.ID)
		http.Redirect(w, r, TwoFactorCodePath, http.StatusSeeOther)
		return
	}
	log.Printf("🔑 user id=%d signed in", acct.User.ID)
	http.Redirect(w, r, signedInDestination(w, r, afterSignIn(r, nextStep(acct), acct.Role)), http.StatusSeeOther)
}

func (h *OnboardingHandler) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil && h.Service != nil {
		if err := h.Service.SignOut(r.Context(), c.Value); err != nil {
			log.Println("❌ sign out error:", err)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: h.secureCookies(), SameSite: http.SameSiteLaxMode,
	})
	forgetReturn(w)
	ClearTaskTimingCookie(w) // a task-timing session ends with its sign-in (#1224)
	http.Redirect(w, r, "/?msg=signedout", http.StatusSeeOther)
}

func (h *OnboardingHandler) showSetup(w http.ResponseWriter, r *http.Request) {
	acct, ok := h.account(w, r)
	if !ok {
		return
	}
	if acct.Workspace != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	notice := ""
	if r.URL.Query().Get("deleted") == "1" {
		notice = "Your business was deleted. You can set up a new one below, or simply close this page."
	}
	// New owners get one question (#1204); the full form stays one tap
	// away for anyone who wants to fill everything in now.
	form := render.WorkspaceForm{FullName: acct.User.FullName, Quick: r.URL.Query().Get("details") != "1"}
	h.renderSetup(w, http.StatusOK, acct, form, nil, "", notice)
}

func (h *OnboardingHandler) createWorkspace(w http.ResponseWriter, r *http.Request) {
	acct, ok := h.account(w, r)
	if !ok {
		return
	}
	if acct.Workspace != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	_ = r.ParseForm()
	form := render.WorkspaceForm{
		FullName:     r.PostFormValue("fullName"),
		BusinessName: r.PostFormValue("businessName"),
		Industry:     r.PostFormValue("industry"),
		TeamSize:     r.PostFormValue("teamSize"),
		State:        r.PostFormValue("state"),
		SalesTaxRate: r.PostFormValue("salesTaxRate"),
		TimeZone:     r.PostFormValue("timeZone"),
		Country:      r.PostFormValue("country"),
		Quick:        r.PostFormValue("quick") == "1",
	}
	if form.Quick && strings.TrimSpace(form.FullName) == "" {
		// Saving the workspace also saves the owner's name: keep the one
		// already on the account instead of blanking it.
		form.FullName = acct.User.FullName
	}
	if form.Quick && form.TimeZone != "" {
		// The quick page sends the device's zone without asking. One the
		// Data page would refuse is dropped, not shown as an error the
		// owner never chose.
		if _, err := config.ParseBusinessLocation(strings.TrimSpace(form.TimeZone)); err != nil {
			form.TimeZone = ""
		}
	}

	ws, err := h.Service.CreateWorkspace(r.Context(), acct.User.ID, services.WorkspaceInput(form))
	var verrs services.ValidationErrors
	switch {
	case err == nil:
		log.Printf("🏢 workspace id=%d created by user id=%d", ws.ID, acct.User.ID)
		log.Printf("growth_event=workspace_created workspace_id=%d", ws.ID)
		// The rate was checked with the rest of the form. If saving it
		// fails the business still exists, and New sale shows the rate as
		// not set, so the owner can enter it there.
		if rate, set, _ := services.ParseSalesTaxRate(form.SalesTaxRate); set && h.TaxRates != nil {
			if err := h.TaxRates.SetTaxRate(r.Context(), ws.ID, acct.User.ID, rate); err != nil {
				log.Printf("❌ workspace id=%d: sales tax rate from setup not saved: %v", ws.ID, err)
			}
		}
		if afterSignIn(r, "/dashboard", domain.RoleOwner) == PlanTasksPath {
			// A plan is waiting for confirmation: show it before the tour.
			http.Redirect(w, r, PlanTasksPath, http.StatusSeeOther)
			return
		}
		if form.Quick && h.GoOnline != "" {
			log.Printf("growth_event=quick_setup workspace_id=%d", ws.ID)
			http.Redirect(w, r, h.GoOnline, http.StatusSeeOther)
			return
		}
		if h.BusinessSetup {
			http.Redirect(w, r, BusinessSetupPath, http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, afterBusinessSetup, http.StatusSeeOther)
	case errors.Is(err, services.ErrAlreadyOnboarded):
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
	case errors.As(err, &verrs):
		h.renderSetup(w, http.StatusUnprocessableEntity, acct, form, verrs, "Please fix the highlighted fields.")
	default:
		log.Println("❌ create workspace error:", err)
		h.renderSetup(w, http.StatusInternalServerError, acct, form, nil, "Could not create your workspace. Please try again.")
	}
}

func (h *OnboardingHandler) renderSetup(w http.ResponseWriter, status int, acct domain.Account, form render.WorkspaceForm, errs map[string]string, msg string, notice ...string) {
	w.Header().Set("Cache-Control", "no-store")
	page := "onboarding"
	if form.Quick {
		page = "onboarding_quick"
	}
	h.Renderer.RenderStatus(w, status, page, &render.RenderData{
		Title:  "Set up your workspace",
		Page:   "onboarding",
		Errors: errs,
		Auth: render.AuthView{
			Error:         msg,
			Notice:        strings.Join(notice, " "),
			UserEmail:     acct.User.Email,
			PlatformAdmin: acct.PlatformAdmin,
			Workspace:     form,
			Industries:    services.Industries,
			TeamSizes:     services.TeamSizes,
			States:        services.USStates,
			TimeZones:     setupTimeZones(form.TimeZone),
			Countries:     countryChoices(),
		},
	})
}

func setupTimeZones(posted string) []render.TimeZoneChoice {
	choices := services.SetupTimeZones(posted)
	out := make([]render.TimeZoneChoice, len(choices))
	for i, c := range choices {
		out[i] = render.TimeZoneChoice(c)
	}
	return out
}

// account loads the signed-in account, or redirects home and returns false.
func (h *OnboardingHandler) account(w http.ResponseWriter, r *http.Request) (domain.Account, bool) {
	if h.Service == nil {
		http.Error(w, "DB not configured", http.StatusServiceUnavailable)
		return domain.Account{}, false
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		homeWith(w, r, "signin")
		return domain.Account{}, false
	}
	acct, err := h.Service.Account(r.Context(), c.Value)
	if errors.Is(err, services.ErrSecondFactorNeeded) {
		http.Redirect(w, r, TwoFactorCodePath, http.StatusSeeOther)
		return domain.Account{}, false
	}
	if err != nil {
		if !errors.Is(err, services.ErrNotSignedIn) {
			log.Println("❌ session lookup error:", err)
		}
		homeWith(w, r, "signin")
		return domain.Account{}, false
	}
	return acct, true
}

// verifyURL is the absolute URL of the sign-in link page.
func (h *OnboardingHandler) verifyURL(r *http.Request) (string, bool) {
	return publicURL(h.BaseURL, h.Dev, r, "/auth/verify")
}

func (h *OnboardingHandler) secureCookies() bool {
	return secureCookies(h.BaseURL, h.Dev)
}

// publicURL is the absolute URL of path for links in emails.
func publicURL(baseURL string, dev bool, r *http.Request, path string) (string, bool) {
	if baseURL != "" {
		return baseURL + path, true
	}
	// Trusting the Host header would let anyone get emails with links that
	// point at their own domain, so this is for local development only.
	if dev && r.Host != "" {
		return "http://" + r.Host + path, true
	}
	return "", false
}

// SecureCookies reports whether cookies need the Secure flag: always,
// except in development over plain HTTP.
func SecureCookies(baseURL string, dev bool) bool { return secureCookies(baseURL, dev) }

func secureCookies(baseURL string, dev bool) bool {
	return strings.HasPrefix(baseURL, "https://") || !dev
}

// cookieMaxAge is the longest lifetime browsers accept for a cookie.
const cookieMaxAge = 400 * 24 * 60 * 60

func setSessionCookie(w http.ResponseWriter, value string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:  SessionCookie,
		Value: value,
		Path:  "/",
		// The browser keeps the cookie for its maximum (400 days); the
		// server decides when the session ends (see SessionTTL), so a
		// session renewed on the server stays signed in here too.
		MaxAge:   cookieMaxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// PlatformAdminPath is where AumKeeper staff start: the overview of every
// business, with links to the other staff pages.
const PlatformAdminPath = "/admin"

// nextStep is where a freshly signed-in user goes: their business, or
// workspace setup when they have none. AumKeeper staff with no business of
// their own go to the staff pages instead of being asked to set one up
// (#889); /onboarding still opens for them if they ask for it.
func nextStep(acct domain.Account) string {
	switch {
	case acct.Workspace != nil:
		return "/dashboard"
	case acct.PlatformAdmin:
		return PlatformAdminPath
	}
	return "/onboarding"
}
