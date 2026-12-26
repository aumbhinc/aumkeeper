package handlers

import (
	"errors"
	"net/http"
	"os"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/pickupexpiry"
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
	RequestOnly     bool
	Slug, StoreName string
	Currency        string
	Pickup          domain.PickupDetails
	Lines           []cartLine
	Subtotal, Tax   int64
	// TaxName is what the business calls the tax; ShowTax is off for a
	// business that charges none where only registered ones do (#1339).
	TaxName currency.Tax
	ShowTax bool
	Total   int64
	// TaxIncluded means Tax is inside the prices and the total.
	TaxIncluded bool
	// TaxAdded and TaxNotes replace the one tax line when an item has a tax
	// category (domain.TaxLines).
	TaxAdded, TaxNotes []domain.TaxLine
	Quote              string
	CanSubmit          bool
	// PickupNotice explains why orders are off now (paused, closed).
	PickupNotice string
	PickupReady  string
	// Slots are the pickup times open to choose, when the store schedules
	// pickup (#531).
	Slots []slotChoice
	// RulesLine says when an order is cancelled by itself, and PolicyNote
	// is the store's own words about cancellations (#1556).
	RulesLine, PolicyNote string
	// After a refused submit (#528): what was typed, what to fix, and why
	// the totals need a fresh look.
	Form    checkoutForm
	Errors  []checkoutFieldError
	Changed string
}

type checkoutForm struct{ Name, Email, Phone, Slot, Note string }

// slotChoice is one pickup time in the checkout list. Value is the slot's
// start as RFC 3339 UTC.
type slotChoice struct{ Value, Label string }

type checkoutFieldError struct{ Field, Message string }

// HasError reports whether field has a problem, for aria-invalid.
func (v guestCheckoutView) HasError(field string) bool {
	for _, e := range v.Errors {
		if e.Field == field {
			return true
		}
	}
	return false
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
			StorefrontNotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		view, ok := checkoutPage(w, r, db, store, submit, key)
		if !ok {
			return
		}
		renderCheckout(w, http.StatusOK, view)
	})
}

// renderCheckout writes the checkout page.
func renderCheckout(w http.ResponseWriter, status int, view guestCheckoutView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = commercePages.ExecuteTemplate(w, "guest_checkout.html", view)
}

// checkoutPage prices the cart in r against current prices, stock and tax
// and signs a fresh quote. When ok is false it has already answered (an
// empty cart, a changed cart or an error).
func checkoutPage(w http.ResponseWriter, r *http.Request, db repository.CommerceDB, store repository.Storefront, submit bool, key []byte) (guestCheckoutView, bool) {
	slug := store.Slug
	items := readCartCookie(r, store.WorkspaceID)
	if len(items) == 0 {
		http.Redirect(w, r, "/shop/"+slug+"/cart", http.StatusSeeOther)
		return guestCheckoutView{}, false
	}
	view := guestCheckoutView{
		Slug: slug, StoreName: store.DisplayName, Currency: store.Currency, Pickup: store.PickupDetails(), TaxName: store.Tax,
		CanSubmit: submit && len(key) >= 32 && store.PickupLocationReady(),
	}
	for _, item := range items {
		line := cartLine{ID: item.ID, Quantity: item.Quantity}
		var stock int
		err := db.QueryRow(r.Context(), `SELECT p.name,(p.online_price*100)::bigint,p.stock_quantity FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND p.online_pickup`, slug, store.WorkspaceID, item.ID).Scan(&line.Name, &line.Price, &stock)
		requestable := false
		if err == nil && stock == 0 {
			requestable, err = repository.CanRequestPickup(r.Context(), db, store, item.ID)
			view.RequestOnly = view.RequestOnly || requestable
		}
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !requestable && stock < item.Quantity) {
			renderShopMessage(w, http.StatusConflict, "Something in your cart changed", "An item can't be picked up in that quantity any more.", "/shop/"+slug+"/cart", "Review your cart")
			return view, false
		}
		if err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return view, false
		}
		line.Total = line.Price * int64(line.Quantity)
		view.Subtotal += line.Total
		view.Lines = append(view.Lines, line)
	}
	tax, err := storeTax(r.Context(), db, store)
	if err != nil {
		http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
		return view, false
	}
	if view.Subtotal > 999999999999 {
		http.Error(w, "Order exceeds checkout limit", http.StatusBadRequest)
		return view, false
	}
	unitPrices := make([]int64, 0, len(view.Lines))
	taxes, err := repository.ProductTaxes(r.Context(), db, store.WorkspaceID, cartIDs(items))
	if err != nil {
		http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
		return view, false
	}
	prices := make([]domain.PriceLine, 0, len(view.Lines))
	for _, line := range view.Lines {
		unitPrices = append(unitPrices, line.Price)
		prices = append(prices, domain.PriceLine{UnitCents: line.Price, Quantity: line.Quantity, Tax: taxes[line.ID]})
	}
	priced, totals, err := domain.PriceSale(prices, domain.Discount{}, tax)
	if err != nil {
		http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
		return view, false
	}
	view.Tax, view.Total, view.ShowTax = totals.Tax, totals.Total, !store.Tax.Quiet(tax.Rate)
	view.TaxIncluded = tax.Inclusive
	var codes []string
	if len(taxes) > 0 {
		var amounts []domain.TaxAmount
		for i, line := range view.Lines {
			code := ""
			if t := taxes[line.ID]; t != nil {
				code = t.Code()
			}
			codes = append(codes, code)
			sold := priced[i].Sold
			amounts = append(amounts, domain.TaxAmount{LineTax: sold.LineTax, Net: sold.Net, TaxCents: sold.TaxCents})
		}
		view.TaxAdded, view.TaxNotes = domain.TaxLines(domain.SumTax(amounts), tax.Inclusive, true, store.Tax.Label())
		view.ShowTax = view.ShowTax || view.Tax > 0
	}
	if len(key) >= 32 {
		view.Quote, err = signCheckoutQuote(key, checkoutQuote{RequestOnly: view.RequestOnly, WorkspaceID: store.WorkspaceID, Slug: slug, Items: items, Total: view.Total, UnitPrices: unitPrices, Tax: view.Tax, TaxIncluded: view.TaxIncluded, TaxCodes: codes}, time.Now())
		if err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return view, false
		}
	}
	if view.Quote == "" {
		view.CanSubmit = false
	}
	if view.CanSubmit {
		p := pickupFor(r, db, store)
		view.CanSubmit, view.PickupNotice, view.PickupReady = p.Open, p.Notice, p.Ready
		rules, err := repository.PickupRulesFor(r.Context(), db, store.WorkspaceID)
		if err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return view, false
		}
		view.RulesLine, view.PolicyNote = checkoutRulesLine(rules), rules.Note
		// A store that schedules pickup takes orders for open slots even
		// while closed now, unless paused. Fail closed if unreadable.
		slots, cfg, err := repository.OpenPickupSlots(r.Context(), db, store, time.Now())
		if err != nil {
			http.Error(w, "Checkout unavailable", http.StatusServiceUnavailable)
			return view, false
		}
		if view.RequestOnly {
			view.PickupReady = ""
			return view, true
		}
		if cfg.Enabled() && len(p.Hours) > 0 && !store.PickupPaused {
			for _, sl := range slots {
				view.Slots = append(view.Slots, slotChoice{Value: sl.Start.UTC().Format(time.RFC3339), Label: repository.PickupSlotLabel(sl)})
			}
			view.CanSubmit, view.PickupReady = len(view.Slots) > 0, ""
			view.PickupNotice = ""
			if !view.CanSubmit {
				view.PickupNotice = "Every pickup time is taken or closed right now. Check back soon."
			}
		}
	}
	return view, true
}

// checkoutRulesLine tells the customer, before they order, when the order
// would be cancelled by itself. It is "" when automatic cancelling is off.
func checkoutRulesLine(p domain.PickupRules) string {
	if !pickupexpiry.Enabled(os.Getenv) {
		return ""
	}
	s := "The store has " + p.Hours() + " to accept your order"
	if p.HoldBooked {
		s += ", or until your pickup time has ended if that is later"
	}
	s += ". If it doesn't, the order is cancelled and you pay nothing."
	if p.CollectDays > 0 {
		s += " Once it's ready, the store keeps it for " + p.Days() + "."
	}
	return s
}
