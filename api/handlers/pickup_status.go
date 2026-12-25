package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupexpiry"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

// pickupStatusRefresh is how often an open order's status page reloads
// itself. It needs no JavaScript, and it stops once the order is collected
// or cancelled.
const pickupStatusRefresh = 60

// PickupStatusPath is where a guest checks their order. The secret travels
// in the query string, which the access log never records.
func PickupStatusPath(slug, token string) string {
	return "/shop/" + slug + "/order?" + url.Values{"t": {token}}.Encode()
}

type pickupStatusView struct {
	PolicyNote  string // the store's own words about cancellations
	Store       repository.Storefront
	Code        string
	Title       string
	Message     string
	Next        string
	Stage       string
	Step        int // 1 received, 2 preparing, 3 ready, 4 collected; 0 cancelled
	PlacedAt    string
	UpdatedAt   string
	Lines       []cartLine
	Due, Total  int64
	TaxIncluded int64 // inside Total; 0 when not included
	TaxName     string
	Refresh     int
	RefreshLink string
	Terminal    bool
	// Delayed is true when the store's own estimate has passed and the order
	// is still not ready.
	Delayed bool
	// PickupTime is what the customer booked, while the order is open (#531).
	PickupTime string
}

type pickupRecoverView struct {
	Store   repository.Storefront
	Sent    bool
	Invalid bool
}

func privatePage(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
}

// NewPickupStatusHandler shows a guest their own pickup order. It only
// reads: opening the link (a mail scanner may do so) changes nothing.
// Without a valid link it offers to email a fresh one.
func NewPickupStatusHandler(db repository.CommerceDB, loc *time.Location) http.Handler {
	if loc == nil {
		loc = time.UTC
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privatePage(w)
		if db == nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		store, err := repository.TrackingStorefront(r.Context(), db, r.PathValue("slug"))
		if err != nil {
			storefrontUnavailable(w, r, err)
			return
		}
		token := r.URL.Query().Get("t")
		if token == "" {
			renderPickupRecover(w, http.StatusOK, pickupRecoverView{Store: store})
			return
		}
		status, err := repository.PickupStatusByToken(r.Context(), db, store.WorkspaceID, token, time.Now())
		if err != nil {
			if !errors.Is(err, repository.ErrStatusLink) {
				log.Printf("pickup status for store %d: %v", store.WorkspaceID, err)
				renderShopMessage(w, http.StatusServiceUnavailable, "We couldn't load your order", "Please try again in a moment.", PickupStatusPath(store.Slug, token), "Try again")
				return
			}
			// Unknown, expired, revoked and another store's links all look alike.
			renderPickupRecover(w, http.StatusNotFound, pickupRecoverView{Store: store, Invalid: true})
			return
		}
		renderPickupStatus(w, pickupStatusFor(store, status, token, loc, time.Now()))
	})
}

func pickupStatusFor(store repository.Storefront, s repository.PickupStatus, token string, loc *time.Location, now time.Time) pickupStatusView {
	// The store's own time zone, as at checkout; loc is for a store with none.
	if store.TimeZone != "" {
		loc = repository.StoreLocation(store)
	}
	// With automatic cancelling off nothing keeps a deadline, so none is stated.
	if !pickupexpiry.Enabled(os.Getenv) {
		s.Times.AcceptBy, s.Deadlines.AcceptBy, s.Deadlines.CollectBy = nil, nil, nil
	}
	when := func(t time.Time) string { return t.In(loc).Format("Mon, Jan 2 at 3:04 PM MST") }
	v := pickupStatusView{
		Store: store, Code: domain.Order{Number: s.Number}.Code(), Stage: s.Stage,
		PlacedAt: when(s.PlacedAt), UpdatedAt: when(s.UpdatedAt),
		Due: s.DueCents, Total: s.TotalCents, TaxIncluded: s.TaxIncludedCents, TaxName: currency.InlineTaxName(s.TaxName), Terminal: s.Terminal(),
		RefreshLink: PickupStatusPath(store.Slug, token),
	}
	if !v.Terminal {
		v.PolicyNote = s.Deadlines.Note
	}
	for _, line := range s.Lines {
		v.Lines = append(v.Lines, cartLine{Name: line.Name, Quantity: line.Quantity, Total: line.TotalCents})
	}
	// The store's estimate: a time today, or the day too when it is another day.
	estimate := ""
	late := false
	if s.EstimateAt != nil {
		at := s.EstimateAt.In(loc)
		estimate = at.Format("3:04 PM")
		y, m, d := at.Date()
		ny, nm, nd := now.In(loc).Date()
		if y != ny || m != nm || d != nd {
			estimate = at.Format("Mon, Jan 2 at 3:04 PM")
		}
		late = now.After(*s.EstimateAt)
	}
	pay := "You pay when you pick up."
	if s.DueCents == 0 {
		pay = "Nothing is left to pay."
	}
	switch s.Stage {
	case "accepted":
		v.Step, v.Title = 1, "Accepted"
		v.Message = store.DisplayName + " accepted your order."
		if estimate != "" {
			v.Message += " It should be ready about " + estimate + "."
		}
		v.Next = "Wait for the store to mark it ready before you go. " + pay
	case "preparing":
		v.Step, v.Title = 2, "Being prepared"
		v.Message = store.DisplayName + " is getting your order ready."
		if estimate != "" {
			v.Message += " It should be ready about " + estimate + "."
		}
		v.Next = "Wait for the store to mark it ready before you go. " + pay
	case "ready":
		v.Step, v.Title = 3, "Ready for pickup"
		v.Message = "Your order is waiting for you at " + store.DisplayName + "."
		v.Next = "Bring your order number " + v.Code + ". " + pay
		if by := repository.PickupDeadlineLabel(s.Deadlines.CollectBy, loc); by != "" {
			v.Next += " Please collect it by " + by + ". After that the order is cancelled."
		}
	case "collected":
		v.Step, v.Title = 4, "Picked up"
		v.Message = "This order was collected. Thank you!"
	case "cancelled":
		v.Step, v.Title = 0, "Cancelled"
		v.Message = "This order was cancelled. You will not be charged for it."
		if s.Uncollected {
			v.Message = "This order was ready but was not collected in time, so it was cancelled. You will not be charged for it."
		} else if s.DeclineReason != "" {
			v.Message = "The store couldn't take this order: " + s.DeclineReason + ". You will not be charged for it."
		}
		v.Next = "Contact the store if you think this is a mistake."
	default:
		v.Step, v.Title = 1, "Received"
		v.Message = store.DisplayName + " has your order and will start preparing it soon."
		v.Next = "We'll show it here when it's ready. " + pay
		if by := repository.PickupDeadlineLabel(s.Deadlines.AcceptBy, loc); by != "" {
			v.Next += " If the store hasn't accepted it by " + by + ", it is cancelled and you pay nothing."
		}
	}
	if late && (s.Stage == "accepted" || s.Stage == "preparing") {
		// Past the store's own estimate and still not ready.
		v.Delayed, v.Title = true, "Running late"
		v.Message = store.DisplayName + " is taking longer than expected to get your order ready. It was due about " + estimate + "."
		v.Next = "Wait for the store to mark it ready before you go, or contact the store. " + pay
	}
	// A deadline from the store's own rules (#1556) is kept as it is.
	if by := s.Times.AcceptBy; by != nil && s.Stage == "new" && !strings.Contains(v.Next, "accepted it by") {
		v.Next += " If the store hasn't accepted it by " + when(*by) + ", it is cancelled and you pay nothing."
	}
	if !v.Terminal {
		v.PickupTime = pickupTimeLabel(s.Times.Slot, loc)
		if s.Times.Slot != nil {
			v.PickupTime += " (store time)"
		}
		v.Refresh = pickupStatusRefresh
	}
	return v
}

func renderPickupStatus(w http.ResponseWriter, v pickupStatusView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if err := commercePages.ExecuteTemplate(w, "order_status.html", v); err != nil {
		log.Printf("render order status: %v", err)
	}
}

func renderPickupRecover(w http.ResponseWriter, status int, v pickupRecoverView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Replaces privatePage's no-referrer: this page has a form (#1377).
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.WriteHeader(status)
	if err := commercePages.ExecuteTemplate(w, "order_recover.html", v); err != nil {
		log.Printf("render order recover: %v", err)
	}
}

func storefrontUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		StorefrontNotFound(w, r)
		return
	}
	http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
}

// NewPickupRecoverHandler emails a new status link to the address used at
// checkout. Every request gets the same answer, so it cannot be used to
// learn which orders or addresses exist. A new link retires the old one.
// perAddress limits emails per store and address; it is counted only after
// the order number and address match. The route also has a per-visitor
// limit, which is what bounds wrong guesses.
func NewPickupRecoverHandler(db repository.CommerceDB, mailer mail.Mailer, baseURL string, perAddress *RateLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privatePage(w)
		if db == nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPost || !guestCheckoutSameOrigin(r) {
			http.Error(w, "Invalid request", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2048)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		store, err := repository.TrackingStorefront(r.Context(), db, r.PathValue("slug"))
		if err != nil {
			storefrontUnavailable(w, r, err)
			return
		}
		email := strings.ToLower(strings.TrimSpace(r.PostForm.Get("email")))
		code := r.PostForm.Get("order")
		done := pickupRecoverView{Store: store, Sent: true}
		if email == "" || len(email) > 254 {
			renderPickupRecover(w, http.StatusOK, done)
			return
		}
		orderID, to, err := repository.FindPickupForRecovery(r.Context(), db, store.WorkspaceID, code, email)
		if err != nil {
			if !errors.Is(err, repository.ErrNotFound) {
				log.Printf("pickup link recovery for store %d: %v", store.WorkspaceID, err)
			}
			renderPickupRecover(w, http.StatusOK, done)
			return
		}
		// Only a request that names a real order for this address uses up the
		// address's allowance, so a stranger who guesses order numbers cannot
		// run it out before the owner asks.
		if perAddress != nil && !perAddress.Allow(fmt.Sprintf("%d:%s", store.WorkspaceID, email)) {
			renderPickupRecover(w, http.StatusOK, done)
			return
		}
		if mailer == nil {
			// Never issue a link nobody can receive: the current one keeps working.
			renderPickupRecover(w, http.StatusOK, done)
			return
		}
		token, err := repository.IssuePickupStatusLink(r.Context(), db, store.WorkspaceID, orderID, time.Now())
		if err != nil {
			log.Printf("pickup link recovery for order %d: %v", orderID, err)
			renderPickupRecover(w, http.StatusOK, done)
			return
		}
		sendPickupStatusLink(r.Context(), mailer, baseURL, store, to, token)
		renderPickupRecover(w, http.StatusOK, done)
	})
}

func pickupStatusURL(baseURL, slug, token string) string {
	return strings.TrimRight(baseURL, "/") + PickupStatusPath(slug, token)
}

func sendPickupStatusLink(ctx context.Context, mailer mail.Mailer, baseURL string, store repository.Storefront, to, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pickupMailTimeout)
	defer cancel()
	if err := mailer.Send(ctx, mail.Message{
		To:       to,
		FromName: store.DisplayName + " via AumKeeper",
		ReplyTo:  store.ContactEmail,
		Subject:  "Your order link from " + store.DisplayName,
		Body: fmt.Sprintf("Here is your private link to check your pickup order at %s:\n\n%s\n\nThis link replaces any earlier one. Don't share it. If you didn't ask for it, you can ignore this email.\n",
			store.DisplayName, pickupStatusURL(baseURL, store.Slug, token)),
	}); err != nil {
		// Never log the link or the address.
		log.Printf("pickup status link email for store %d failed: %v", store.WorkspaceID, err)
	}
}
