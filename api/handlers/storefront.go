package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

func NewPublicStorefrontHandler(db repository.CommerceDB) http.Handler {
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
		view := struct {
			Store    repository.Storefront
			Products []repository.PublicProduct
			Next     int
		}{Store: store, Products: products}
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
