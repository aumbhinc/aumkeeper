package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	netmail "net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupmail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

type guestSubmitDB interface {
	repository.CommerceDB
	Begin(context.Context) (pgx.Tx, error)
}

// guestCheckoutSameOrigin accepts an order only from a page on the same
// store address. Current browsers say so with Sec-Fetch-Site; older ones
// (Safari before 16.4, some in-app browsers) send only Origin, which must
// then match the host. Unlike the site-wide check, a request with neither
// header is refused: placing an order always comes from the checkout page.
func guestCheckoutSameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
		return true
	case "":
	default:
		return false
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// GuestOrderCaps are the online order limits applied at checkout: at most
// 60 pickup orders an hour per store, and 5 an hour per email address
// across all stores (#552). Repeated submits of one checkout don't count.
var GuestOrderCaps = repository.GuestOrderCaps{PerStorePerHour: 60, PerEmailPerHour: 5}

// NewGuestSubmitHandler is disabled unless explicitly enabled and configured.
func NewGuestSubmitHandler(db guestSubmitDB, key []byte, enabled bool, mailer mail.Mailer, baseURL string) http.Handler {
	key = append([]byte(nil), key...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !enabled || len(key) < 32 || db == nil {
			http.Error(w, "Checkout is in preview", http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPost || !guestCheckoutSameOrigin(r) {
			log.Printf("guest checkout refused: method=%s sec-fetch-site=%q origin-present=%t path=%s",
				r.Method, r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin") != "", r.URL.Path)
			http.Error(w, "Invalid request", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if err != nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		// Invisible direction marks are removed, not refused (#1322).
		clean := func(field string) string {
			return strings.TrimSpace(repository.StripDirectionMarks(r.PostForm.Get(field)))
		}
		form := checkoutForm{Name: clean("name"), Email: strings.TrimSpace(r.PostForm.Get("email")), Phone: clean("phone"), Slot: strings.TrimSpace(r.PostForm.Get("slot")), Note: clean("note")}
		// again shows checkout once more with what the shopper typed, the
		// current totals and what to fix. No order was placed (#528).
		again := func(status int, problems []checkoutFieldError, changed string) {
			if len(readCartCookie(r, store.WorkspaceID)) == 0 {
				// No cart in this browser to show again.
				text := changed
				if text == "" {
					text = "Check your name, email and phone number."
				}
				renderShopMessage(w, status, "Let's check your order again", text+" No order was placed.", "/shop/"+store.Slug+"/cart", "Review your cart")
				return
			}
			view, ok := checkoutPage(w, r, db, store, true, key)
			if !ok {
				return
			}
			view.Form, view.Errors, view.Changed = form, problems, changed
			renderCheckout(w, status, view)
		}
		q, err := verifyCheckoutQuote(key, r.PostForm.Get("quote"), store.WorkspaceID, slug, time.Now())
		if errors.Is(err, errCheckoutExpired) {
			// A retry long after a lost answer: this page may have placed
			// its order already, so look before asking for it again (#1513).
			placed, lookupErr := repository.GuestOrderPlaced(r.Context(), db, store.WorkspaceID, q.Token)
			if lookupErr != nil {
				log.Printf("guest checkout: look up expired checkout: %v", lookupErr)
				renderShopMessage(w, http.StatusServiceUnavailable, "We couldn't check your order", "Your order may already be placed. Check your email for a confirmation, or contact the store before you order again. "+store.ContactEmail, "/shop/"+store.Slug, "Back to the store")
				return
			}
			if placed {
				setCartCookie(w, r, store.Slug, "", -1)
				renderOrderPlaced(w, http.StatusConflict, orderPlacedView{Store: store, Repeat: true})
				return
			}
		}
		if err != nil {
			again(http.StatusBadRequest, nil, "This checkout page expired, so we checked your order again. Review the total and place your order again.")
			return
		}
		if problems := contactProblems(form); len(problems) > 0 {
			again(http.StatusBadRequest, problems, "")
			return
		}
		if q.RequestOnly {
			// Reprice the current cart and require the same signed request.
			// Never silently upgrade a request to a stock-moving order.
			v, ok := checkoutPage(w, r, db, store, true, key)
			if !ok {
				return
			}
			current, e := verifyCheckoutQuote(key, v.Quote, store.WorkspaceID, slug, time.Now())
			if e != nil || !v.CanSubmit || !current.RequestOnly || !slices.Equal(q.Items, current.Items) || !slices.Equal(q.UnitPrices, current.UnitPrices) || q.Total != current.Total || q.Tax != current.Tax {
				again(http.StatusConflict, nil, "Availability or pricing changed. Review your cart again.")
				return
			}
			var msg strings.Builder
			msg.WriteString("Pickup request. Verify all items and contact the customer before pickup. No stock reserved or sale recorded.\n")
			for _, line := range v.Lines {
				fmt.Fprintf(&msg, "%d × #%d %.32s\n", line.Quantity, line.ID, line.Name)
			}
			if form.Note != "" {
				fmt.Fprintf(&msg, "Customer note: %s", form.Note)
			}
			if utf8.RuneCountInString(msg.String()) > 2000 {
				again(http.StatusBadRequest, nil, "Split this request into smaller carts or shorten the note.")
				return
			}
			id, repeat, e := repository.CreateServiceInquiry(r.Context(), db, repository.NewInquiry{WorkspaceID: store.WorkspaceID, Name: form.Name, Email: form.Email, Phone: form.Phone, Message: msg.String(), Token: "pickup-" + q.Token}, InquiryCaps)
			if e != nil {
				if errors.Is(e, repository.ErrInquiryLimit) {
					again(http.StatusTooManyRequests, nil, "Too many requests. Please try later.")
					return
				}
				log.Printf("pickup request failed for workspace %d", store.WorkspaceID)
				renderShopMessage(w, http.StatusServiceUnavailable, "Unable to confirm receipt", "Contact the store before retrying.", "/shop/"+slug, "Back to store")
				return
			}
			if !repeat && mailer != nil {
				go pickupmail.DeliverQuoteAlertNow(context.Background(), db, mailer, baseURL, store.WorkspaceID, id)
			}
			setCartCookie(w, r, slug, "", -1)
			renderShopMessage(w, http.StatusOK, fmt.Sprintf("Pickup request #%d received", id), "Wait for the store to confirm your items and pickup time before traveling. Nothing has been reserved or charged.", "/shop/"+slug, "Back to store")
			return
		}
		g := repository.GuestPickup{WorkspaceID: store.WorkspaceID, Slug: slug, Name: form.Name, Email: form.Email, Phone: form.Phone, Token: q.Token, ExpectedCents: q.Total, ExpectedTax: q.Tax, TaxIncluded: q.TaxIncluded, UnitPrices: q.UnitPrices, TaxCodes: q.TaxCodes, Caps: GuestOrderCaps, Note: form.Note}
		for _, item := range q.Items {
			g.Items = append(g.Items, domain.OrderItem{ProductID: item.ID, Quantity: item.Quantity})
		}
		if form.Slot != "" {
			if t, err := time.Parse(time.RFC3339, form.Slot); err == nil {
				g.SlotStart = t
			}
		}
		o, err := repository.CreateGuestPickup(r.Context(), db, g)
		var duplicate *repository.ErrAlreadyPlaced
		var soldOut *repository.ErrInsufficientStock
		var unavailable *repository.ErrPickupUnavailable
		switch {
		case err == nil:
			view := orderPlacedView{Store: store, Pickup: o.PickupDetails, Code: o.Code(), Tax: domain.Cents(o.Tax), ShowTax: !store.Tax.Quiet(o.TaxRate) || o.Tax > 0, TaxIncluded: o.TaxInclusive, Total: domain.Cents(o.Total), Email: form.Email}
			if o.HasTaxCategories() {
				view.TaxAdded, view.TaxNotes = o.TaxLines()
			}
			if o.PickupDetails != nil {
				view.Store.DisplayName = o.PickupDetails.StoreName
				view.Store.ContactEmail = o.PickupDetails.ContactEmail
			}
			if o.PickupSlot != nil {
				view.SlotLabel = repository.PickupSlotLabel(*o.PickupSlot)
			}
			for _, it := range o.Items {
				view.Lines = append(view.Lines, cartLine{Name: it.Name, Quantity: it.Quantity, Total: domain.Cents(it.LineTotal)})
			}
			// A private link to follow the order (#526). The order stands
			// without it; the customer can request one later.
			statusURL := ""
			if token, err := repository.IssuePickupStatusLink(r.Context(), db, store.WorkspaceID, o.ID, time.Now()); err != nil {
				log.Printf("pickup order %d: status link not issued: %v", o.ID, err)
			} else {
				view.StatusLink = PickupStatusPath(store.Slug, token)
				statusURL = pickupStatusURL(baseURL, store.Slug, token)
			}
			w.Header().Set("Referrer-Policy", "no-referrer")
			view.Emailed = sendCheckoutMail(r.Context(), db, mailer, baseURL, store.WorkspaceID, o.ID, statusURL)
			// The cart has been ordered: empty it.
			setCartCookie(w, r, store.Slug, "", -1)
			renderOrderPlaced(w, http.StatusCreated, view)
		case errors.As(err, &duplicate):
			// A double tap, a refresh or a retry after a lost response. The
			// order was placed once. Its details stay private: the guest
			// has the confirmation email or the recovery page (#526).
			// Empty the cart here too (both copies), or a retry would
			// invite a second order.
			setCartCookie(w, r, store.Slug, "", -1)
			renderOrderPlaced(w, http.StatusConflict, orderPlacedView{Store: store, Repeat: true})
		case errors.As(err, &soldOut):
			// Another shopper took the last units first.
			renderShopMessage(w, http.StatusConflict, "Some items just sold out", "There isn't enough "+soldOut.Product+" left for your order. No order was placed.", "/shop/"+store.Slug+"/cart", "Review your cart")
		case errors.As(err, &unavailable):
			// Paused, closed or past the last order time since checkout
			// opened. The cart cookie is kept.
			renderShopMessage(w, http.StatusConflict, "Pickup orders aren't being taken right now", unavailable.Availability.Message(time.Now())+" No order was placed, and your cart is saved.", "/shop/"+store.Slug+"/cart", "Back to your cart")
		case errors.Is(err, repository.ErrPickupSlotRequired):
			again(http.StatusBadRequest, []checkoutFieldError{{Field: "slot", Message: "Choose a pickup time."}}, "Choose a pickup time. No order was placed.")
		case errors.Is(err, repository.ErrPickupSlotTaken):
			// Filled or passed since checkout opened. The cart is kept and
			// the page lists the times still open.
			form.Slot = ""
			again(http.StatusConflict, nil, "That pickup time is no longer available. Your cart is saved. Choose another time below. No order was placed.")
		case errors.Is(err, repository.ErrPickupAddressRequired):
			renderShopMessage(w, http.StatusConflict, "Pickup unavailable", "The store is not taking pickup orders right now. Your cart is saved.", "/shop/"+store.Slug+"/cart", "Back to your cart")
		case errors.Is(err, repository.ErrQuoteChanged):
			again(http.StatusConflict, nil, "A price or the "+store.Tax.Inline()+" changed since you opened checkout. Your total was "+currency.For(store.Currency).Plain(q.Total)+". Review the new total below and place your order again.")
		case errors.Is(err, repository.ErrStoreOrderLimit):
			w.Header().Set("Retry-After", "3600")
			renderShopMessage(w, http.StatusTooManyRequests, "This store can't take more online orders right now", "It has received a lot of orders in the last hour. No order was placed. Try again later, or contact the store. "+store.ContactEmail, "/shop/"+store.Slug, "Back to the store")
		case errors.Is(err, repository.ErrEmailOrderLimit):
			w.Header().Set("Retry-After", "3600")
			renderShopMessage(w, http.StatusTooManyRequests, "Too many orders for this email", "This email address has placed several online orders in the last hour. No order was placed. Try again later.", "/shop/"+store.Slug+"/cart", "Review your cart")
		case errors.Is(err, repository.ErrAgeRestrictedOnline):
			// The owner restricted an item after it went into the cart.
			renderShopMessage(w, http.StatusConflict, "An item can't be ordered online", "One of the items in your cart is age-restricted and sold in store only. Remove it from your cart to continue. No order was placed.", "/shop/"+store.Slug+"/cart", "Review your cart")
		case errors.Is(err, repository.ErrGuestPickup):
			again(http.StatusBadRequest, []checkoutFieldError{{Field: "name", Message: "Check your name, email and phone number."}}, "")
		default:
			renderShopMessage(w, http.StatusConflict, "We couldn't confirm your order", "Contact the store before you try again. "+store.ContactEmail, "/shop/"+store.Slug, "Back to the store")
		}
	})
}

type orderPlacedView struct {
	Store      repository.Storefront
	Pickup     *domain.PickupDetails
	Code       string // the order reference
	Lines      []cartLine
	Tax, Total int64
	// ShowTax and TaxIncluded are as in guestCheckoutView.
	ShowTax, TaxIncluded bool
	TaxAdded, TaxNotes   []domain.TaxLine
	Emailed              bool   // the mail server accepted the confirmation
	Email                string // where the confirmation went
	StatusLink           string // relative link to the private status page
	SlotLabel            string // the chosen pickup time, when the store schedules pickup
	// Repeat is a submit of an order that was already placed.
	Repeat bool
}

// contactProblems checks the checkout contact form, so each problem is
// named next to its field and nothing typed is lost.
func contactProblems(f checkoutForm) []checkoutFieldError {
	var out []checkoutFieldError
	if f.Name == "" || utf8.RuneCountInString(f.Name) > 100 {
		out = append(out, checkoutFieldError{"name", "Enter your name (up to 100 characters)."})
	} else if repository.HasUnsafeText(f.Name) {
		// The owner reads the name in a plain-text email, where a line
		// break could pass for a line of the email itself.
		out = append(out, checkoutFieldError{"name", "Enter your name on one line (up to 100 characters)."})
	}
	if addr, err := netmail.ParseAddress(f.Email); err != nil || addr.Address != f.Email || len(f.Email) > 254 {
		out = append(out, checkoutFieldError{"email", "Enter an email address like name@example.com."})
	}
	if f.Phone == "" || !validStorePhone(f.Phone) {
		out = append(out, checkoutFieldError{"phone", "Enter a phone number with 7 to 15 digits."})
	}
	// The note is optional (#1302). Like the name, it goes into the owner's
	// plain-text email and the pickup task, so it stays on one line.
	if !repository.ValidCheckoutNote(f.Note) {
		out = append(out, checkoutFieldError{"note", "Keep your note for the store to one line of up to 200 characters."})
	}
	return out
}

func renderOrderPlaced(w http.ResponseWriter, status int, view orderPlacedView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = commercePages.ExecuteTemplate(w, "order_placed.html", view)
}
