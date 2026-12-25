package handlers

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// storefrontView is the catalog page, for customers or the owner's preview.
type storefrontView struct {
	Store    repository.Storefront
	Products []repository.PublicProduct
	Ordering bool
	// Asking: the store takes quote requests for items marked for them
	// (#1192 WP06). It needs no pickup address.
	Asking bool
	Next   int
	// Preview is the owner's read-only preview: no cart, and a banner
	// saying whether customers can see the store.
	Preview bool
	// OwnerEdit shows the store's signed-in owner a link to Store Studio
	// (#1223). Never set for customers, previews or the sample store.
	OwnerEdit bool
	// CanEditDirect offers the owner Edit Mode on their own store (#1225):
	// OwnerEdit and DirectEdit both on. EditMode is set while it is open
	// (?edit=1); ExitHref leaves it. Customers never get either.
	CanEditDirect bool
	EditMode      bool
	ExitHref      string
	// Draft is the owner's Store Studio draft preview (#931): Preview is
	// also set, and Theme is the draft's.
	Draft bool
	// Sample is the made-up store at /demo/store: Preview is also set.
	Sample bool
	// DraftHeroImage is set with Draft when the draft has its own hero
	// picture (#925); it replaces the live banner in the draft preview.
	DraftHeroImage bool
	// Theme is the look to render, defaults filled in (#921); Accent is
	// the chosen accent, "" for the default.
	Theme  domain.StoreTheme
	Accent string
	// Promo is the promotion banner to show, if any (#929).
	Promo *storePromoView
	// TypeScale is the chosen type scale (#924), "" for the standard one.
	TypeScale string
	// SEOTitle and SEODescription are the page's <title> and meta
	// description (#928): the owner's text, or a fallback from the store.
	SEOTitle, SEODescription string
	// PhotoBase is the path product pictures are served under.
	PhotoBase string
	BrandBase string
	// Search and category filter (issue 522). Filtered is true when either
	// is set; NextHref keeps them on the next page.
	Query, Category string
	Categories      []string
	Filtered        bool
	Later           bool // a page after the first
	NextHref        string
	// Partial is true when the store has products on other pages.
	Partial bool
	// The saved cart, not the quantities being chosen on this page.
	CartCount int
	CartCents int64
	// Pickup is whether pickup orders are taken right now, and the hours.
	Pickup pickupState
	// The standard page's shelf (#1729): category tiles, the "ready to
	// order" choice and the pager. All empty on the kitchen layout.
	Tiles  []shopTile
	Choice *shopChoice
	Pager  *shopPager
	// offered is how many of the store's products are sold or quoted online
	// in any way, when the shelf counted them (offeredKnown).
	offered      int
	offeredKnown bool
}

// catalogText reads a search or category value from the address: trimmed
// and at most 100 characters.
func catalogText(r *http.Request, name string) string {
	s := []rune(strings.TrimSpace(r.URL.Query().Get(name)))
	if len(s) > 100 {
		s = s[:100]
	}
	return string(s)
}

// Money is how the store's prices are written, for the page's own total.
func (v storefrontView) Money() currency.Currency { return currency.For(v.Store.Currency) }

// CartItems reports whether any listed item can go in the cart. A store
// that only takes quote requests shows no cart button.
func (v storefrontView) CartItems() bool {
	for _, p := range v.Products {
		if p.Pickup || p.Delivery || p.Shipping {
			return true
		}
	}
	return false
}

// ShowOnly reports whether customers can look at every item in the store but
// neither order nor ask about any: the owner chose a catalog (#1499). A
// search, a category or one page of several says nothing about the store,
// unless the store's products were counted.
func (v storefrontView) ShowOnly() bool {
	if v.Filtered || v.Later || v.Next != 0 {
		return false
	}
	if v.Partial {
		// Another page may hold what this one lacks: only a count of the
		// whole store can say that nothing in it is sold online.
		return v.offeredKnown && v.offered == 0 && len(v.Products) > 0
	}
	for _, p := range v.Products {
		if p.Pickup || p.Delivery || p.Shipping || p.Inquiry {
			return false
		}
	}
	return len(v.Products) > 0
}

// DirectEdit turns on Edit Mode on the owner's own storefront (#1225,
// AUM_DIRECT=on). It stays off in production until Edit Mode can change
// something (#1226), so owners never see a mode that does nothing.
var DirectEdit bool

// DirectEditEnabled reads AUM_DIRECT for DirectEdit at start-up. Only the
// exact value "on" turns Edit Mode on: unset, empty or anything else keeps
// it off, so production is off unless someone switches it on on purpose.
func DirectEditEnabled() bool { return os.Getenv("AUM_DIRECT") == "on" }

// directEditState decides Edit Mode for one storefront request: it is
// offered only to the store's own owner with DirectEdit on, and open only
// when that owner asked for it with ?edit=1. Anyone else's ?edit=1 is
// ignored.
func directEditState(r *http.Request, isOwner bool) (offer, editing bool) {
	offer = isOwner && DirectEdit
	return offer, offer && r.URL.Query().Get("edit") == "1"
}

// StoreOwnerCheck reports whether the request comes from the signed-in
// owner of the business with this workspace ID. It must fail closed: no
// session, another business, an admin or member, or a lookup error is false.
type StoreOwnerCheck func(r *http.Request, workspaceID int) bool

// NewPublicStorefrontHandler serves a published store. With an owner check,
// the store's own signed-in owner also sees an "Edit my website" link to
// Store Studio at the bottom of the page (Operation Aum Direct, #1223).
// Customers never see it.
func NewPublicStorefrontHandler(db repository.CommerceDB, ordering bool, owner ...StoreOwnerCheck) http.Handler {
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
		after := 0
		if raw := r.URL.Query().Get("after"); raw != "" {
			after, err = strconv.Atoi(raw)
			if err != nil || after < 0 {
				http.Error(w, "Invalid page", http.StatusBadRequest)
				return
			}
		}
		filter := repository.CatalogFilter{AfterID: after, Search: catalogText(r, "q"), Category: catalogText(r, "category")}
		// The standard page lists what can be ordered first, a page at a
		// time (#1729). The kitchen layout keeps its own arrangement.
		shelf := store.Theme.Resolved().Layout != "kitchen"
		var products []repository.PublicProduct
		total := 0
		if shelf {
			filter.AfterID, filter.Page, filter.ReadyOnly = 0, 1, r.URL.Query().Get("show") == "ready"
			if raw := r.URL.Query().Get("page"); raw != "" {
				filter.Page, err = strconv.Atoi(raw)
				if err != nil || filter.Page < 1 || filter.Page > 100000 {
					http.Error(w, "Invalid page", http.StatusBadRequest)
					return
				}
			}
			products, total, err = repository.PublicCatalogPage(r.Context(), db, store, filter)
		} else {
			products, err = repository.PublicCatalogFiltered(r.Context(), db, store, filter)
		}
		if err != nil {
			http.Error(w, "Catalog temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		view := storefrontView{Store: store, Products: products, Ordering: ordering && store.PickupLocationReady(), Asking: ordering,
			PhotoBase: "/shop/" + store.Slug + "/photo/", BrandBase: "/shop/" + store.Slug + "/branding/",
			Query: filter.Search, Category: filter.Category, Filtered: filter.Search != "" || filter.Category != ""}
		// An old ?after= link to a standard store opens page one as page one.
		view.Later = filter.Page > 1 || (!shelf && after > 0)
		// The filter is a convenience: without the category list the
		// search still works.
		view.Categories, _ = repository.PublicCategories(r.Context(), db, store)
		view.Categories = store.Theme.Categories.Apply(view.Categories)
		if view.Ordering {
			view.Pickup = pickupFor(r, db, store)
		}
		view.Partial = after > 0 || len(products) == 100
		if shelf {
			view.Partial = total > len(products)
			// Without the counts the page still works: no numbers, no choice.
			counts, all, _ := repository.PublicCategoryCounts(r.Context(), db, store)
			view.applyShelf(filter, total, counts, all)
		} else if len(products) == 100 {
			view.Next = products[len(products)-1].ID
			if featured := store.Theme.Featured; store.Theme.Layout == "kitchen" && after == 0 && !view.Filtered && slices.Contains(view.Categories, featured) {
				// Without them the page still works.
				if ps, err := repository.PublicCatalogFiltered(r.Context(), db, store, repository.CatalogFilter{Category: featured}); err == nil {
					view.Products, view.Next = withFeatured(products, ps)
				}
			}
			next := url.Values{"after": {strconv.Itoa(view.Next)}}
			if filter.Search != "" {
				next.Set("q", filter.Search)
			}
			if filter.Category != "" {
				next.Set("category", filter.Category)
			}
			view.NextHref = "?" + next.Encode()
		}
		if view.Ordering {
			view.CartCount, view.CartCents, _ = cartSummary(r.Context(), db, store, readCartCookie(r, store.WorkspaceID))
		}
		for _, isOwner := range owner {
			if isOwner != nil && isOwner(r, store.WorkspaceID) {
				view.OwnerEdit = true
			}
		}
		view.CanEditDirect, view.EditMode = directEditState(r, view.OwnerEdit)
		view.ExitHref = "/shop/" + store.Slug
		// Customers only ever see the published theme.
		view.applyTheme(store.Theme)
		view.applyPromo(store.Theme, store, time.Now())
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

// applyTheme sets the look the page renders with.
func (v *storefrontView) applyTheme(t domain.StoreTheme) {
	v.Theme = t.Resolved()
	v.Accent = t.Accent
	v.SEOTitle = t.PageTitle(v.Store.DisplayName)
	v.SEODescription = t.PageDescription(v.Store.DisplayName, v.Store.Description)
	if v.Kitchen() && t.SEO.Description == "" {
		// Search results show the same short text as the page.
		v.SEODescription = t.PageDescription(v.Store.DisplayName, v.KitchenAbout())
	}
	v.TypeScale = t.Type
	if v.TypeScale == domain.StoreTypeScales[0] {
		v.TypeScale = ""
	}
}
