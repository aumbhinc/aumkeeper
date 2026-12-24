package handlers

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"strconv"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// productPageView is one product's own page (#1192 WP03).
type productPageView struct {
	Store   repository.Storefront
	Product repository.PublicProduct
	// Ordering is whether this store takes orders; CanOrder whether this
	// product can be added to the cart now; Asking whether it takes quote
	// requests (#1192 WP06).
	Ordering, CanOrder, Asking bool
	PhotoURL                   string
	Accent, TypeScale          string
	// Options are the sizes or options of this product, itself included;
	// empty when it has none. Bag is the fashion layout (#1497).
	Options []repository.PublicProduct
	Bag     bool
}

// NewPublicProductHandler serves /shop/{slug}/p/{id}: a product the owner
// put in an enabled store, priced or not, from that store only. Anything
// else is 404, so a link stops working when the product or the store is
// taken offline. Adding to the cart goes through the existing cart, which
// keeps its own price, stock and pickup checks.
func NewPublicProductHandler(db repository.CommerceDB, ordering bool) http.Handler {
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
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id <= 0 {
			http.NotFound(w, r)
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
		if serveAgeGate(w, r, store) {
			return
		}
		p, err := repository.PublicProductByID(r.Context(), db, store, id)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Product temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := productPageView{Store: store, Product: p, Ordering: ordering && store.PickupLocationReady()}
		view.CanOrder = view.Ordering && p.InStock && p.Pickup
		view.Asking = ordering && p.Inquiry
		if p.PhotoVersion != 0 {
			view.PhotoURL = "https://" + r.Host + "/shop/" + store.Slug + "/photo/" + strconv.Itoa(p.ID) + "?v=" + strconv.FormatInt(p.PhotoVersion, 10)
		}
		// Without them the page still sells this one option.
		if opts, err := repository.PublicProductOptions(r.Context(), db, store, p.Family); err != nil {
			log.Printf("❌ product options product=%d: %v", p.ID, err)
		} else if len(opts) > 1 {
			view.Options = opts
		}
		view.Bag = store.Theme.Layout == "fashion"
		t := store.Theme
		view.Accent = t.Accent
		if t.Type != "" && t.Type != domain.StoreTypeScales[0] {
			view.TypeScale = t.Type
		}
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "product.html", view); err != nil {
			http.Error(w, "Product temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(buf.Bytes())
	})
}
