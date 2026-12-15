package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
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
		q, err := verifyCheckoutQuote(key, r.PostForm.Get("quote"), store.WorkspaceID, slug, time.Now())
		if err != nil {
			renderShopMessage(w, http.StatusBadRequest, "Let's check the price again", "This checkout page is out of date. No order was placed.", "/shop/"+store.Slug+"/cart", "Review your cart")
			return
		}
		g := repository.GuestPickup{WorkspaceID: store.WorkspaceID, Slug: slug, Name: strings.TrimSpace(r.PostForm.Get("name")), Email: strings.TrimSpace(r.PostForm.Get("email")), Phone: strings.TrimSpace(r.PostForm.Get("phone")), Token: q.Token, ExpectedCents: q.Total, ExpectedTax: q.Tax, UnitPrices: q.UnitPrices, Caps: GuestOrderCaps}
		for _, item := range q.Items {
			g.Items = append(g.Items, domain.OrderItem{ProductID: item.ID, Quantity: item.Quantity})
		}
		o, err := repository.CreateGuestPickup(r.Context(), db, g)
		var duplicate *repository.ErrAlreadyPlaced
		var soldOut *repository.ErrInsufficientStock
		var unavailable *repository.ErrPickupUnavailable
		switch {
		case err == nil:
			view := orderPlacedView{Store: store, Pickup: o.PickupDetails, Code: o.Code(), Tax: domain.Cents(o.Tax), Total: domain.Cents(o.Total)}
			if o.PickupDetails != nil {
				view.Store.DisplayName = o.PickupDetails.StoreName
				view.Store.ContactEmail = o.PickupDetails.ContactEmail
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
			http.SetCookie(w, &http.Cookie{Name: "aum_cart", Path: "/shop/" + store.Slug + "/cart", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			renderOrderPlaced(w, http.StatusCreated, view)
		case errors.As(err, &duplicate):
			renderOrderPlaced(w, http.StatusConflict, orderPlacedView{Store: store})
		case errors.As(err, &soldOut):
			// Another shopper took the last units first.
			renderShopMessage(w, http.StatusConflict, "Some items just sold out", "There isn't enough "+soldOut.Product+" left for your order. No order was placed.", "/shop/"+store.Slug+"/cart", "Review your cart")
		case errors.As(err, &unavailable):
			// Paused, closed or past the last order time since checkout
			// opened. The cart cookie is kept.
			renderShopMessage(w, http.StatusConflict, "Pickup orders aren't being taken right now", unavailable.Availability.Message(time.Now())+" No order was placed, and your cart is saved.", "/shop/"+store.Slug+"/cart", "Back to your cart")
		case errors.Is(err, repository.ErrPickupAddressRequired):
			renderShopMessage(w, http.StatusConflict, "Pickup unavailable", "The store is not taking pickup orders right now. Your cart is saved.", "/shop/"+store.Slug+"/cart", "Back to your cart")
		case errors.Is(err, repository.ErrQuoteChanged):
			renderShopMessage(w, http.StatusConflict, "Let's check the price again", "A price changed since you opened checkout. No order was placed.", "/shop/"+store.Slug+"/cart", "Review your cart")
		case errors.Is(err, repository.ErrStoreOrderLimit):
			w.Header().Set("Retry-After", "3600")
			renderShopMessage(w, http.StatusTooManyRequests, "This store can't take more online orders right now", "It has received a lot of orders in the last hour. No order was placed. Try again later, or contact the store. "+store.ContactEmail, "/shop/"+store.Slug, "Back to the store")
		case errors.Is(err, repository.ErrEmailOrderLimit):
			w.Header().Set("Retry-After", "3600")
			renderShopMessage(w, http.StatusTooManyRequests, "Too many orders for this email", "This email address has placed several online orders in the last hour. No order was placed. Try again later.", "/shop/"+store.Slug+"/cart", "Review your cart")
		case errors.Is(err, repository.ErrGuestPickup):
			renderShopMessage(w, http.StatusBadRequest, "Check your details", "Enter your name, a valid email and a phone number. No order was placed.", "/shop/"+store.Slug+"/cart/checkout", "Try again")
		default:
			renderShopMessage(w, http.StatusConflict, "We couldn't confirm your order", "Contact the store before you try again. "+store.ContactEmail, "/shop/"+store.Slug, "Back to the store")
		}
	})
}

type orderPlacedView struct {
	Store      repository.Storefront
	Pickup     *domain.PickupDetails
	Code       string // empty for a repeated submit
	Lines      []cartLine
	Tax, Total int64
	Emailed    bool
	StatusLink string // relative link to the private status page
}

func renderOrderPlaced(w http.ResponseWriter, status int, view orderPlacedView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = commercePages.ExecuteTemplate(w, "order_placed.html", view)
}
