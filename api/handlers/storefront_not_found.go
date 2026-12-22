package handlers

import (
	"bytes"
	"net/http"
	"strings"
	"sync/atomic"
)

// storeAppOrigin holds the app's own origin. The routes are built a second
// time once the database is ready, while the first set is already answering
// requests, so it is read and written atomically.
var storeAppOrigin atomic.Pointer[string]

// SetStoreAppOrigin sets the app's own origin, such as
// "https://aumkeeper.com", from BASE_URL. The store-not-found page links
// there so its buttons work on a shop subdomain or an owner's domain too.
// Empty means relative links, which is right on the app's own host.
func SetStoreAppOrigin(origin string) {
	origin = strings.TrimSuffix(origin, "/")
	storeAppOrigin.Store(&origin)
}

// StorefrontNotFound answers a store address that serves nothing: no such
// store, a store that isn't online, or a path the shop doesn't have
// (#1198). The status stays 404. The page is the same in every case and
// names no store, so it never shows whether an unpublished store exists.
// Visitors get a way back to AumKeeper; an owner gets the steps to put their
// store live, behind the normal sign-in.
func StorefrontNotFound(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex")
	origin := ""
	if p := storeAppOrigin.Load(); p != nil {
		origin = *p
	}
	view := struct{ Home, OwnerLink string }{origin + "/", origin + "/online-store"}
	var buf bytes.Buffer
	if err := commercePages.ExecuteTemplate(&buf, "store_not_found.html", view); err != nil {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes())
	}
}
