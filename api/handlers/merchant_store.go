package handlers

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/httpsec"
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
	// Notice confirms what the last action did ("Saved.", "Your store
	// is live.", "Your store is now private.").
	Notice   string
	Error    string
	Ordering bool
	// Products is how many products customers would see.
	Products int
	repository.Storefront
}

// onlineStoreNotices confirm the resulting state after each action.
var onlineStoreNotices = map[string]string{
	"1":       "Saved. Whether customers can see your store has not changed.",
	"live":    "Your store is live. Customers can see it now.",
	"private": "Your store is now private. Customers can't see it, and you can still preview it.",
}

var storeSlugPattern = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

// reservedStoreSlugs match the storefronts table's CHECK constraint.
var reservedStoreSlugs = map[string]bool{"www": true, "api": true, "admin": true, "app": true, "mail": true, "auth": true, "support": true, "shop": true, "dashboard": true, "static": true, "assets": true}

// storeDetailsProblem checks the details form against the storefronts
// table's limits, so a bad field gets a message naming it instead of a
// database error (#144). It returns "" when the details can be saved.
func storeDetailsProblem(s repository.Storefront) string {
	for _, v := range []string{s.DisplayName, s.Description, s.ContactEmail} {
		// PostgreSQL rejects NUL bytes and invalid UTF-8 in text.
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return "Remove unsupported characters from the store details."
		}
	}
	switch {
	case s.DisplayName == "" || !storeSlugPattern.MatchString(s.Slug):
		return "Enter a store name and a URL identifier using lowercase letters, numbers or hyphens."
	case reservedStoreSlugs[s.Slug]:
		return "That URL identifier is reserved. Choose another."
	case utf8.RuneCountInString(s.DisplayName) > 120:
		return "Use a store name of 120 characters or fewer."
	case utf8.RuneCountInString(s.Description) > 2000:
		return "Use a description of 2,000 characters or fewer."
	case utf8.RuneCountInString(s.ContactEmail) > 254:
		return "Use a contact email of 254 characters or fewer."
	}
	return ""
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
			// Reject cross-site posts with the same rule as the site-wide
			// check. Requiring Sec-Fetch-Site blocked every save from
			// browsers that do not send it, without a log line (#144).
			if !httpsec.IsSameOrigin(r) {
				log.Printf("storefront save rejected workspace=%d reason=cross_site", ws)
				http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			// Going live and making private are their own actions, so
			// saving the details below never changes what customers see.
			if action := r.PostForm.Get("action"); action == "publish" || action == "unpublish" {
				live := action == "publish"
				err := repository.SetStorefrontLive(r.Context(), db, ws, live)
				switch {
				case errors.Is(err, pgx.ErrNoRows):
					http.Redirect(w, r, "/online-store", http.StatusSeeOther)
				case err != nil:
					log.Printf("storefront publish failed workspace=%d error_type=%T", ws, err)
					http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
				case live:
					http.Redirect(w, r, "/online-store?saved=live", http.StatusSeeOther)
				default:
					http.Redirect(w, r, "/online-store?saved=private", http.StatusSeeOther)
				}
				return
			}
			s := repository.Storefront{WorkspaceID: ws, Slug: strings.TrimSpace(r.PostForm.Get("slug")), DisplayName: strings.TrimSpace(r.PostForm.Get("name")), Description: r.PostForm.Get("description"), ContactEmail: strings.TrimSpace(r.PostForm.Get("email"))}
			s.Slug = strings.ToLower(s.Slug)
			showError := func(status int, message string) {
				renderPage(status, merchantStoreView{Storefront: s, Error: message})
			}
			if msg := storeDetailsProblem(s); msg != "" {
				showError(http.StatusBadRequest, msg)
				return
			}
			if err := repository.SaveStorefrontDetails(r.Context(), db, ws, s); err != nil {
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
		s, err := repository.OwnerStorefront(r.Context(), db, ws)
		if errors.Is(err, pgx.ErrNoRows) {
			s, err = repository.Storefront{WorkspaceID: ws}, nil
		}
		if err != nil {
			http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
			return
		}
		view := merchantStoreView{Storefront: s, Notice: onlineStoreNotices[r.URL.Query().Get("saved")]}
		if s.Slug != "" {
			// The address is shown while hidden too, so the owner knows
			// where the store will be.
			view.StoreURL = "/shop/" + s.Slug
			if shopDomain != "" {
				view.StoreURL = "https://" + s.Slug + "." + shopDomain + view.StoreURL
			}
			view.StoreAddress = strings.TrimPrefix(view.StoreURL, "https://")
			if view.Products, err = repository.StorefrontProductCount(r.Context(), db, ws); err != nil {
				http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		renderPage(http.StatusOK, view)
	})
}
