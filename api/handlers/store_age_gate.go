package handlers

// The age check at the door of an online store (#1166, Operation Aum
// Identity WP-03). A store that sells to adults only can ask visitors to
// confirm they are 18 or 21 or older before they see it. It is the
// visitor's own statement, labeled as such, and never a substitute for
// checking ID: the page says ID is checked at pickup, and age-limited
// products stay off the online store regardless (#1164).
//
// It is not enforcement: only the store's front page and product pages
// ask, so a direct link to the cart, checkout or order pages skips it.
// What keeps restricted products from online sale is #1164, not this.

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/repository"
)

// ageConfirmDays is how long a visitor's answer is remembered for a store.
const ageConfirmDays = 30

// ageCookieName is the cookie that remembers a visitor's answer for one
// store. Slugs are lowercase letters, digits and hyphens, so the name is a
// valid cookie name.
func ageCookieName(slug string) string { return "aum_age_" + slug }

// ageConfirmed reports whether the visitor has said they are at least the
// store's age.
func ageConfirmed(r *http.Request, store repository.Storefront) bool {
	c, err := r.Cookie(ageCookieName(store.Slug))
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(c.Value)
	return err == nil && n >= store.AgeGate
}

// serveAgeGate shows the age check instead of the page when the store has
// one and the visitor hasn't answered it. It reports whether it did.
func serveAgeGate(w http.ResponseWriter, r *http.Request, store repository.Storefront) bool {
	if store.AgeGate == 0 || ageConfirmed(r, store) {
		return false
	}
	view := struct {
		Store repository.Storefront
		Next  string
	}{store, r.URL.RequestURI()}
	var buf bytes.Buffer
	if err := commercePages.ExecuteTemplate(&buf, "age_gate.html", view); err != nil {
		http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
		return true
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Robots-Tag", "noindex")
	if r.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes())
	}
	return true
}

// safeStoreReturn is where to go after answering: the page the visitor
// asked for when it is a page of this store, else the store's front page.
func safeStoreReturn(slug, next string) string {
	base := "/shop/" + slug
	if next == base || (strings.HasPrefix(next, base+"/") || strings.HasPrefix(next, base+"?")) &&
		!strings.ContainsAny(next, "\\\r\n") && !strings.Contains(next, "//") {
		return next
	}
	return base
}

// NewStoreAgeConfirmHandler records a visitor's answer to a store's age
// check (POST /shop/{slug}/age, confirm=yes) and sends them on.
func NewStoreAgeConfirmHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if db == nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		store, err := repository.PublicStorefront(r.Context(), db, r.PathValue("slug"))
		if errors.Is(err, pgx.ErrNoRows) {
			StorefrontNotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil || r.PostForm.Get("confirm") != "yes" {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		if store.AgeGate > 0 {
			http.SetCookie(w, &http.Cookie{
				Name: ageCookieName(store.Slug), Value: strconv.Itoa(store.AgeGate), Path: "/",
				MaxAge: ageConfirmDays * 24 * 60 * 60, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
			})
		}
		http.Redirect(w, r, safeStoreReturn(store.Slug, r.PostForm.Get("next")), http.StatusSeeOther)
	})
}
