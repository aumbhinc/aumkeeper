package handlers

import (
	"errors"
	"net/http"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5"
)

func validBrandKind(kind string) bool {
	return kind == "logo" || kind == "banner"
}

func NewPublicStorefrontBrandHandler(db repository.StorefrontQueryer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := r.PathValue("kind")
		if !validBrandKind(kind) {
			http.NotFound(w, r)
			return
		}
		data, contentType, err := repository.PublicStorefrontBrand(r.Context(), db, r.PathValue("slug"), kind)
		writeStorefrontBrand(w, r, data, contentType, err)
	})
}

func NewMerchantStorefrontBrandHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		kind := r.PathValue("kind")
		if !validBrandKind(kind) {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			data, contentType, err := repository.PreviewStorefrontBrand(r.Context(), db, ws, kind)
			writeStorefrontBrand(w, r, data, contentType, err)
		case http.MethodPost:
			if !httpsec.IsSameOrigin(r) {
				http.Error(w, "This request was blocked.", http.StatusForbidden)
				return
			}
			var err error
			if r.URL.Query().Get("action") == "remove" {
				err = repository.RemoveStorefrontBrand(r.Context(), db, ws, kind)
			} else {
				data, reason := readUploadedImage(w, r)
				if reason != "" {
					http.Redirect(w, r, "/online-store?brand-error="+reason+"#store-branding", http.StatusSeeOther)
					return
				}
				image, imageErr := services.CheckProductImage(data)
				if imageErr != nil {
					http.Redirect(w, r, "/online-store?brand-error=image-invalid#store-branding", http.StatusSeeOther)
					return
				}
				err = repository.SaveStorefrontBrand(r.Context(), db, ws, kind, image)
			}
			if errors.Is(err, pgx.ErrNoRows) {
				http.Redirect(w, r, "/online-store", http.StatusSeeOther)
				return
			}
			if err != nil {
				http.Error(w, "Store branding could not be saved.", http.StatusServiceUnavailable)
				return
			}
			http.Redirect(w, r, "/online-store?saved=branding#store-branding", http.StatusSeeOther)
		}
	})
}

func writeStorefrontBrand(w http.ResponseWriter, r *http.Request, data []byte, contentType string, err error) {
	w.Header().Set("Cache-Control", "no-store")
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
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
