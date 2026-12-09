package handlers

import (
	"context"
	"errors"
	"net/http"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

type guestSubmitDB interface {
	repository.CommerceDB
	Begin(context.Context) (pgx.Tx, error)
}

// NewGuestSubmitHandler is disabled unless explicitly enabled and configured.
func NewGuestSubmitHandler(db guestSubmitDB, key []byte, enabled bool) http.Handler {
	key = append([]byte(nil), key...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !enabled || len(key) < 32 || db == nil {
			http.Error(w, "Checkout is in preview", http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Sec-Fetch-Site") != "same-origin" {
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
			http.Error(w, "Checkout expired or invalid. Review your cart again.", http.StatusBadRequest)
			return
		}
		g := repository.GuestPickup{WorkspaceID: store.WorkspaceID, Slug: slug, Name: r.PostForm.Get("name"), Email: r.PostForm.Get("email"), Phone: r.PostForm.Get("phone"), Token: q.Token, ExpectedCents: q.Total, ExpectedTax: q.Tax, UnitPrices: q.UnitPrices}
		for _, item := range q.Items {
			g.Items = append(g.Items, domain.OrderItem{ProductID: item.ID, Quantity: item.Quantity})
		}
		_, err = repository.CreateGuestPickup(r.Context(), db, g)
		var duplicate *repository.ErrAlreadyPlaced
		switch {
		case err == nil:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("Pickup order received. Payment is due at pickup."))
		case errors.As(err, &duplicate):
			http.Error(w, "This checkout was already submitted. Contact the store to confirm.", http.StatusConflict)
		case errors.Is(err, repository.ErrGuestPickup):
			http.Error(w, "Check your contact details.", http.StatusBadRequest)
		default:
			http.Error(w, "Order could not be confirmed. Contact the store before retrying.", http.StatusConflict)
		}
	})
}
