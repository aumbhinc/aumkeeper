package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// storefrontView is the catalog page, for customers or the owner's preview.
type storefrontView struct {
	Store    repository.Storefront
	Products []repository.PublicProduct
	Ordering bool
	Next     int
	// Preview is the owner's read-only preview: no cart, and a banner
	// saying whether customers can see the store.
	Preview bool
	// PhotoBase is the path product pictures are served under.
	PhotoBase string
	BrandBase string
	// Pickup is whether pickup orders are taken right now, and the hours.
	Pickup pickupState
}

func NewPublicStorefrontHandler(db repository.CommerceDB, ordering bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if db == nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		after := 0
		if raw := r.URL.Query().Get("after"); raw != "" {
			after, err = strconv.Atoi(raw)
			if err != nil || after < 0 {
				http.Error(w, "Invalid page", http.StatusBadRequest)
				return
			}
		}
		products, err := repository.PublicCatalog(r.Context(), db, store, after)
		if err != nil {
			http.Error(w, "Catalog temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := storefrontView{Store: store, Products: products, Ordering: ordering && store.PickupLocationReady(),
			PhotoBase: "/shop/" + store.Slug + "/photo/", BrandBase: "/shop/" + store.Slug + "/branding/"}
		if view.Ordering {
			view.Pickup = pickupFor(r, db, store)
		}
		if len(products) == 100 {
			view.Next = products[len(products)-1].ID
		}
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "storefront.html", view); err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(buf.Bytes())
	})
}

// NewPublicPhotoHandler serves the pictures of published products.
func NewPublicPhotoHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		data, contentType, err := repository.PublicPhoto(r.Context(), db, r.PathValue("slug"), id)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Picture temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		// Short, so a product taken down disappears within the hour.
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(data)
	})
}
