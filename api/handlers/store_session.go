package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"regexp"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

// Store login cookies. The device cookie marks a browser an owner set up as
// the store login screen; the session cookie is one staff member signed in
// with their PIN, ending when the browser closes or after two idle minutes.
const (
	StoreDeviceCookie  = "aumkeeper_store_device"
	StoreSessionCookie = "aumkeeper_store_session"
)

type storeAccountKey struct{}

// storeRoutes are the only requests a PIN sign-in may make: their My Day,
// their own tasks (the handlers check the task is theirs), today's
// checklists and the store screens.
var storeRoutes = []struct {
	method string
	path   *regexp.Regexp
}{
	{http.MethodGet, regexp.MustCompile(`^/myday$`)},
	{http.MethodPost, regexp.MustCompile(`^/myday/clock$`)},
	{http.MethodPost, regexp.MustCompile(`^/checklists/tick$`)},
	{http.MethodPost, regexp.MustCompile(`^/tasks/\d+/action$`)},
	{http.MethodPost, regexp.MustCompile(`^/tasks/\d+/issues(/\d+/(status|delete))?$`)},
	{http.MethodPost, regexp.MustCompile(`^/tasks/\d+/comments$`)},
	{http.MethodGet, regexp.MustCompile(`^/tasks/\d+/media/[^/]+$`)},
	{http.MethodGet, regexp.MustCompile(`^/rounds/\d+(/photo)?$`)},
	{http.MethodPost, regexp.MustCompile(`^/rounds/(\d+/done|report)$`)},
	{http.MethodGet, regexp.MustCompile(`^/store(/pin)?$`)},
	{http.MethodPost, regexp.MustCompile(`^/store/(signin|signout|pin)$`)},
}

func storeAllowed(r *http.Request) bool {
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for _, route := range storeRoutes {
		if route.method == method && route.path.MatchString(r.URL.Path) {
			return true
		}
	}
	return false
}

// storeAccountFrom returns the PIN sign-in for this request, if any.
func storeAccountFrom(r *http.Request) (domain.Account, bool) {
	acct, ok := r.Context().Value(storeAccountKey{}).(domain.Account)
	return acct, ok
}

// StoreSessions runs before the app routes. A live PIN session becomes the
// request's account (RequireWorkspace uses it as is) and may only reach
// storeRoutes; anything else goes back to My Day. An ended session goes
// back to the PIN pad. On a store device with nobody signed in, the home,
// dashboard and My Day pages open the PIN pad.
func StoreSessions(store *services.StoreService, secure bool, next http.Handler) http.Handler {
	if store == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(StoreSessionCookie)
		if err != nil || c.Value == "" {
			if _, err := r.Cookie(StoreDeviceCookie); err == nil && r.Method == http.MethodGet {
				if _, noLogin := r.Cookie(SessionCookie); noLogin != nil {
					switch r.URL.Path {
					case "/", "/myday", "/dashboard":
						http.Redirect(w, r, "/store", http.StatusSeeOther)
						return
					}
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		acct, err := store.Account(r.Context(), c.Value)
		switch {
		case errors.Is(err, services.ErrNotSignedIn):
			clearCookie(w, StoreSessionCookie, secure)
			if storeAllowed(r) && r.URL.Path != "/store" {
				http.Redirect(w, r, "/store?msg=timeout", http.StatusSeeOther)
				return
			}
			next.ServeHTTP(w, r)
			return
		case err != nil:
			log.Println("❌ store session lookup:", err)
			serviceUnavailable(w, r)
			return
		}
		if !storeAllowed(r) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				http.Redirect(w, r, "/myday", http.StatusSeeOther)
				return
			}
			http.Error(w, "Not available on the store login.", http.StatusForbidden)
			return
		}
		ctx := context.WithValue(WithAccount(r.Context(), acct), storeAccountKey{}, acct)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func clearCookie(w http.ResponseWriter, name string, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}
