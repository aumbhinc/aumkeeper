package handlers

import (
	"errors"
	"html"
	"net/http"

	"aumkeeper/internal/consent"
)

// NewUnsubscribeHandler serves GET and POST /unsubscribe/{token} (#812).
// GET only shows a confirmation button, so a mail scanner that opens the
// link does not unsubscribe anyone; POST records the withdrawal.
func NewUnsubscribeHandler(store *consent.Store) *UnsubscribeHandler {
	return &UnsubscribeHandler{store: store}
}

// UnsubscribeHandler withdraws promotional consent from an emailed link.
type UnsubscribeHandler struct{ store *consent.Store }

func (h *UnsubscribeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	store := h.store
	{
		w.Header().Set("Cache-Control", "no-store, private")
		w.Header().Set("Referrer-Policy", "strict-origin")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		token := r.PathValue("token")
		page := func(body string) {
			w.Write([]byte("<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>Unsubscribe</title></head><body><main>" + body + "</main></body></html>"))
		}
		if r.Method == http.MethodPost {
			err := store.Unsubscribe(r.Context(), token)
			switch {
			case errors.Is(err, consent.ErrNotFound):
				w.WriteHeader(http.StatusNotFound)
				page("<h1>Link not recognised</h1><p>This unsubscribe link is not valid.</p>")
			case err != nil:
				w.WriteHeader(http.StatusInternalServerError)
				page("<h1>Something went wrong</h1><p>Please try again.</p>")
			default:
				page("<h1>You are unsubscribed</h1><p>You will not get promotional messages from this business. Order updates and receipts still arrive.</p>")
			}
			return
		}
		page("<h1>Stop promotional messages?</h1><form method=\"post\" action=\"" +
			html.EscapeString(consent.UnsubscribePath(token)) +
			"\"><button type=\"submit\">Unsubscribe</button></form><p>Order updates and receipts will still arrive.</p>")
	}
}
