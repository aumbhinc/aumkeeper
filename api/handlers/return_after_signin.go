package handlers

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// Return after sign-in (#1198). A signed-out owner who opens a page from an
// email (for example /online-store) is sent to sign in, then by the sign-in
// link to the dashboard: the page they asked for was lost. Now the page is
// kept in a short-lived cookie when they are sent to sign in, and a
// signed-in owner with a business is taken back to it. Only a local path
// (safeNext) is ever kept, so the cookie can't send anyone to another site.
// Opening the link in another browser falls back to the usual first page.
const returnCookie = "aum_return"

// returnMaxAge is how long the page is remembered: long enough to fetch a
// sign-in email, short enough not to surprise someone later.
const returnMaxAge = 30 * 60

// returnPath reports whether p is safe to send someone back to: a plain
// local path that a redirect leaves unchanged. It is stricter than safeNext
// because http.Redirect cleans the path, which can turn "/../\\host" into
// "/\\host", a link browsers read as another site.
func returnPath(p string) bool {
	if len(p) > 512 || p == "/" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/auth/") || strings.ContainsRune(p, '\\') {
		return false
	}
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" || strings.ContainsRune(u.Path, '\\') || path.Clean(u.Path) != u.Path {
		return false
	}
	return safeNext(p, "") == p
}

// pageLoad reports whether r is the browser opening a page, not a
// background request such as the dashboard's pickup alert poll: only a
// page is remembered.
func pageLoad(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		dest := r.Header.Get("Sec-Fetch-Dest")
		return mode == "navigate" && (dest == "" || dest == "document")
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// rememberReturn keeps the requested page for after sign-in. Only page
// loads (GET) are kept; a form post or background request never is.
func rememberReturn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !pageLoad(r) {
		return
	}
	p := r.URL.RequestURI()
	if !returnPath(p) {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: returnCookie, Value: url.QueryEscape(p), Path: "/", MaxAge: returnMaxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
}

// takeReturn returns the remembered page, or "" when there is none or it is
// not a local path, and forgets it either way.
func takeReturn(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(returnCookie)
	if err != nil {
		return ""
	}
	forgetReturn(w)
	p, err := url.QueryUnescape(c.Value)
	if err != nil || !returnPath(p) {
		return ""
	}
	return p
}

// forgetReturn drops a remembered page, as on sign-out.
func forgetReturn(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: returnCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

// signedInDestination is where a just-signed-in person goes: the page they
// asked for when they already have a business, otherwise the usual next
// step (business setup, a waiting plan, the dashboard).
func signedInDestination(w http.ResponseWriter, r *http.Request, usual string) string {
	back := takeReturn(w, r)
	if usual == "/dashboard" && back != "" {
		return back
	}
	return usual
}

// sendToSignIn sends a signed-out visitor to sign in, remembering the page.
func sendToSignIn(w http.ResponseWriter, r *http.Request) {
	rememberReturn(w, r)
	homeWith(w, r, "signin")
}
