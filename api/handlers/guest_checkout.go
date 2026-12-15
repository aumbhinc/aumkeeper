package handlers

import (
	"errors"
	"net/http"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// NewGuestCheckoutHandler previews pickup eligibility and current prices,
// with the order form disabled.
func NewGuestCheckoutHandler(db repository.CommerceDB, signingKeys ...[]byte) http.Handler {
	return newGuestCheckout(db, false, signingKeys...)
}

// NewGuestCheckoutHandlerWithOrders is the same page. When submit is true and
// a signing key of at least 32 bytes is set, the contact form is live and
// posts to the order submission handler.
func NewGuestCheckoutHandlerWithOrders(db repository.CommerceDB, submit bool, key []byte) http.Handler {
	return newGuestCheckout(db, submit, key)
}

type guestCheckoutView struct {
	Slug, StoreName string
	Pickup          domain.PickupDetails
	Lines           []cartLine
	Subtotal, Tax   int64
	Total           int64
	Quote           string
	CanSubmit       bool
	// PickupNotice explains why orders are off now (paused, closed).
	PickupNotice string
	PickupReady  string
}

func newGuestCheckout(db repository.CommerceDB, submit bool, signingKeys ...[]byte) http.Handler {
	var key []byte
	if len(signingKeys) == 1 {
		key = append([]byte(nil), signingKeys[0]...)
	}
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
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return
		}
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		items := readCartCookie(r, store.WorkspaceID)
		if len(items) == 0 {
			http.Redirect(w, r, "/shop/"+slug+"/cart", http.StatusSeeOther)
			return
		}
		view := guestCheckoutView{
			Slug: slug, StoreName: store.DisplayName, Pickup: store.PickupDetails(),
			CanSubmit: submit && len(key) >= 32 && store.PickupLocationReady(),
		}
		for _, item := range items {
			line := cartLine{ID: item.ID, Quantity: item.Quantity}
			var stock int
			err := db.QueryRow(r.Context(), `SELECT p.name,(p.online_price*100)::bigint,p.stock_quantity FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND p.online_pickup`, slug, store.WorkspaceID, item.ID).Scan(&line.Name, &line.Price, &stock)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && stock < item.Quantity) {
				renderShopMessage(w, http.StatusConflict, "Something in your cart changed", "An item can't be picked up in that quantity any more.", "/shop/"+slug+"/cart", "Review your cart")
				return
			}
			if err != nil {
				http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
				return
			}
			line.Total = line.Price * int64(line.Quantity)
			view.Subtotal += line.Total
			view.Lines = append(view.Lines, line)
		}
		var rate float64
		if err := db.QueryRow(r.Context(), `SELECT sales_tax_rate::float8 FROM workspaces WHERE id=$1`, store.WorkspaceID).Scan(&rate); err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return
		}
		if view.Subtotal > 999999999999 {
			http.Error(w, "Order exceeds checkout limit", http.StatusBadRequest)
			return
		}
		unitPrices := make([]int64, 0, len(view.Lines))
		prices := make([]domain.PriceLine, 0, len(view.Lines))
		for _, line := range view.Lines {
			unitPrices = append(unitPrices, line.Price)
			prices = append(prices, domain.PriceLine{UnitCents: line.Price, Quantity: line.Quantity})
		}
		_, totals, err := domain.PriceSale(prices, domain.Discount{}, rate, false)
		if err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return
		}
		view.Tax, view.Total = totals.Tax, totals.Total
		if len(key) >= 32 {
			view.Quote, err = signCheckoutQuote(key, checkoutQuote{WorkspaceID: store.WorkspaceID, Slug: slug, Items: items, Total: view.Total, UnitPrices: unitPrices, Tax: view.Tax}, time.Now())
			if err != nil {
				http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		if view.Quote == "" {
			view.CanSubmit = false
		}
		if view.CanSubmit {
			p := pickupFor(r, db, store)
			view.CanSubmit, view.PickupNotice, view.PickupReady = p.Open, p.Notice, p.Ready
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = commercePages.ExecuteTemplate(w, "guest_checkout.html", view)
	})
}
