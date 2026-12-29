package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// NewStorefrontPreviewHandler shows the signed-in owner's store as customers
// see it, also while it is hidden. It is read-only: nothing can be added to
// a cart or ordered from it. Only managers of the workspace can open it, and
// it only ever shows their own workspace's store.
//
//	GET /online-store/preview             the catalog
//	GET /online-store/preview?draft=1     the catalog with the Studio draft's look
//	GET /online-store/preview/photo/{id}  a product's picture
func NewStorefrontPreviewHandler(db repository.CommerceDB, ordering bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if raw := r.PathValue("id"); raw != "" {
			id, err := strconv.Atoi(raw)
			if err != nil || id <= 0 {
				http.NotFound(w, r)
				return
			}
			data, contentType, err := repository.PreviewPhoto(r.Context(), db, ws, id)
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
			w.Header().Set("Cache-Control", "private, max-age=300")
			_, _ = w.Write(data)
			return
		}
		store, err := repository.OwnerStorefront(r.Context(), db, ws)
		if errors.Is(err, pgx.ErrNoRows) {
			// Nothing to preview until the store has a name and address.
			http.Redirect(w, r, "/online-store", http.StatusSeeOther)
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
		products, err := repository.PreviewCatalog(r.Context(), db, ws, after)
		if err != nil {
			http.Error(w, "Catalog temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := storefrontView{Store: store, Products: products, Ordering: ordering && store.PickupLocationReady(), Asking: ordering, Preview: true,
			PhotoBase: "/online-store/preview/photo/", BrandBase: "/online-store/preview/branding/"}
		if len(products) == 100 {
			view.Next = products[len(products)-1].ID
		}
		// ?draft=1 shows the Store Studio draft (#931): the owner's own
		// workspace only, never orderable, and the live store untouched.
		view.applyTheme(store.Theme)
		// The category list follows the look being shown (#927).
		allCategories, _ := repository.StoreCategories(r.Context(), db, ws)
		view.Categories = store.Theme.Categories.Apply(allCategories)
		view.applyPromo(store.Theme, store, time.Now())
		if r.URL.Query().Get("draft") == "1" {
			d, err := repository.LoadStudioDraft(r.Context(), db, ws)
			if err != nil {
				http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
			view.Draft = true
			if view.DraftHeroImage, err = repository.HasStudioHeroImage(r.Context(), db, ws); err != nil {
				http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
			view.applyTheme(d.Theme)
			view.Categories = d.Theme.Categories.Apply(allCategories)
			view.applyPromo(d.Theme, store, time.Now())
		}
		if !view.Kitchen() {
			view.previewTiles()
		}
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "storefront.html", view); err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		_, _ = w.Write(buf.Bytes())
	})
}
