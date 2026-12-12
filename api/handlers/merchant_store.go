package handlers

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type merchantStoreView struct {
	Account  render.AccountBar
	StoreURL string
	// StoreAddress is StoreURL as people read it, without https://.
	StoreAddress string
	// ShopDomain builds the live address preview; Saved confirms a save.
	ShopDomain string
	Saved      bool
	Error      string
	Ordering   bool
	repository.Storefront
}

// ordering says whether shoppers can place orders on this server.
func NewMerchantStoreHandler(db repository.CommerceDB, shopDomain string, ordering ...bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		if !ok || !acct.CanManageTeam() || workspaceID(r) <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		ws := workspaceID(r)
		account := accountBar(acct)
		renderPage := func(status int, view merchantStoreView) {
			view.Account = account
			view.Ordering = len(ordering) > 0 && ordering[0]
			view.ShopDomain = shopDomain
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_ = commercePages.ExecuteTemplate(w, "merchant_store.html", view)
		}

		if r.Method == http.MethodPost {
			// Require browser same-origin form submission; reject missing origin metadata.
			if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
				http.Error(w, "Invalid request origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			s := repository.Storefront{WorkspaceID: ws, Slug: strings.TrimSpace(r.PostForm.Get("slug")), DisplayName: strings.TrimSpace(r.PostForm.Get("name")), Description: r.PostForm.Get("description"), ContactEmail: strings.TrimSpace(r.PostForm.Get("email")), Enabled: r.PostForm.Get("enabled") == "yes"}
			s.Slug = strings.ToLower(s.Slug)
			showError := func(status int, message string) {
				renderPage(status, merchantStoreView{Storefront: s, Error: message})
			}
			if s.DisplayName == "" || !regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$").MatchString(s.Slug) {
				showError(http.StatusBadRequest, "Enter a store name and a URL identifier using lowercase letters, numbers or hyphens.")
				return
			}
			if err := repository.SaveStorefront(r.Context(), db, ws, s); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					log.Printf("storefront save failed workspace=%d sqlstate=%s constraint=%s", ws, pgErr.Code, pgErr.ConstraintName)
					switch pgErr.Code {
					case "23505":
						showError(http.StatusConflict, "This URL identifier is already in use. Choose another.")
						return
					case "23514":
						showError(http.StatusBadRequest, "Check the field limits and choose a different URL identifier.")
						return
					}
				} else {
					log.Printf("storefront save failed workspace=%d error_type=%T", ws, err)
				}
				showError(http.StatusServiceUnavailable, "Store settings are temporarily unavailable. Please try again or contact support.")
				return
			}
			http.Redirect(w, r, "/online-store?saved=1", http.StatusSeeOther)
			return
		}
		s := repository.Storefront{WorkspaceID: ws}
		err := db.QueryRow(r.Context(), `SELECT slug,display_name,description,contact_email,enabled FROM storefronts WHERE workspace_id=$1`, ws).Scan(&s.Slug, &s.DisplayName, &s.Description, &s.ContactEmail, &s.Enabled)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
			return
		}
		view := merchantStoreView{Storefront: s, Saved: r.URL.Query().Get("saved") == "1"}
		if s.Enabled {
			view.StoreURL = "/shop/" + s.Slug
			if shopDomain != "" {
				view.StoreURL = "https://" + s.Slug + "." + shopDomain + view.StoreURL
			}
			view.StoreAddress = strings.TrimPrefix(view.StoreURL, "https://")
		}
		renderPage(http.StatusOK, view)
	})
}
