package handlers

// Service inquiries (#1192 WP06): a service business (glass repair, a
// caterer, a contractor) takes quote requests from its online store
// instead of pickup orders. The customer gives a message and an email or a
// phone number; there is no cart, stock, pickup address or payment. The
// request is stored once per form for the owner, who replies themselves.
// Nothing here emails the customer.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	netmail "net/mail"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// InquiryCaps: at most 30 requests an hour per store and 5 per email or
// phone number, so one form cannot flood an owner.
var InquiryCaps = repository.InquiryCaps{PerStorePerHour: 30, PerContactPerHour: 5}

// inquiryTicketTTL is how long a request form can be sent after it opens.
const inquiryTicketTTL = 6 * time.Hour

type inquiryForm struct {
	Name, Email, Phone, Message string
}

type inquiryView struct {
	Store   repository.Storefront
	Product repository.InquiryProduct
	Ticket  string
	Form    inquiryForm
	Errors  []checkoutFieldError
	Notice  string
	Sent    bool
	Repeat  bool
}

func (v inquiryView) HasError(field string) bool {
	for _, e := range v.Errors {
		if e.Field == field {
			return true
		}
	}
	return false
}

// inquiryTicket signs a fresh form for one item in one store. The nonce is
// what the database keeps once, so a resent form is stored only once.
func inquiryTicket(key []byte, workspaceID int, slug string, productID int, now time.Time) string {
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	nonce := base64.RawURLEncoding.EncodeToString(b[:])
	exp := strconv.FormatInt(now.Add(inquiryTicketTTL).Unix(), 10)
	return nonce + "." + exp + "." + inquiryMAC(key, workspaceID, slug, productID, nonce, exp)
}

func inquiryMAC(key []byte, workspaceID int, slug string, productID int, nonce, exp string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("service-inquiry\x00" + strconv.Itoa(workspaceID) + "\x00" + slug + "\x00" + strconv.Itoa(productID) + "\x00" + nonce + "\x00" + exp))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// verifyInquiryTicket returns the ticket's nonce when it was signed for
// this store and item and has not expired.
func verifyInquiryTicket(key []byte, ticket string, workspaceID int, slug string, productID int, now time.Time) (string, bool) {
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || len(parts[0]) < 16 || len(parts[0]) > 64 {
		return "", false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || now.Unix() > exp {
		return "", false
	}
	want := inquiryMAC(key, workspaceID, slug, productID, parts[0], parts[1])
	if !hmac.Equal([]byte(want), []byte(parts[2])) {
		return "", false
	}
	return parts[0], true
}

func inquiryProblems(f inquiryForm) []checkoutFieldError {
	var out []checkoutFieldError
	if f.Message == "" || utf8.RuneCountInString(f.Message) > 2000 {
		out = append(out, checkoutFieldError{"message", "Describe what you need (up to 2,000 characters)."})
	}
	if f.Name == "" || utf8.RuneCountInString(f.Name) > 100 || strings.IndexFunc(f.Name, unicode.IsControl) >= 0 {
		out = append(out, checkoutFieldError{"name", "Enter your name on one line (up to 100 characters)."})
	}
	if f.Email != "" {
		if addr, err := netmail.ParseAddress(f.Email); err != nil || addr.Address != f.Email || len(f.Email) > 254 {
			out = append(out, checkoutFieldError{"email", "Enter an email address like name@example.com."})
		}
	}
	if f.Phone != "" && !validStorePhone(f.Phone) {
		out = append(out, checkoutFieldError{"phone", "Enter a phone number with 7 to 15 digits."})
	}
	if f.Email == "" && f.Phone == "" {
		out = append(out, checkoutFieldError{"email", "Enter an email address or a phone number so the business can reply."})
	}
	return out
}

func renderInquiry(w http.ResponseWriter, status int, view inquiryView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_ = commercePages.ExecuteTemplate(w, "inquiry.html", view)
}

// NewServiceInquiryHandler serves GET and POST /shop/{slug}/ask. enabled
// and a signing key of at least 32 bytes are both needed to take requests.
func NewServiceInquiryHandler(db repository.CommerceDB, key []byte, enabled bool) http.Handler {
	return NewServiceInquiryHandlerWithAlerts(db, key, enabled, nil, "")
}

// NewServiceInquiryHandlerWithAlerts also emails the business about each
// new request (#1198: an owner must not miss a customer). The request is
// stored first, so a failed email loses nothing: it stays in the inbox.
func NewServiceInquiryHandlerWithAlerts(db repository.CommerceDB, key []byte, enabled bool, mailer mail.Mailer, baseURL string) http.Handler {
	key = append([]byte(nil), key...)
	baseURL = strings.TrimRight(baseURL, "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		post := r.Method == http.MethodPost
		if post {
			if !guestCheckoutSameOrigin(r) {
				http.Error(w, "Invalid request", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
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
		raw := r.URL.Query().Get("product")
		if post {
			raw = r.PostForm.Get("product")
		}
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		product, err := repository.PublicInquiryProduct(r.Context(), db, store, id)
		if errors.Is(err, pgx.ErrNoRows) {
			renderShopMessage(w, http.StatusNotFound, "This item isn't taking requests", "It may have been changed or taken out of the store.", "/shop/"+store.Slug, "Back to the store")
			return
		}
		if err != nil {
			http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		if !enabled || len(key) < 32 {
			renderShopMessage(w, http.StatusServiceUnavailable, "Quote requests aren't open yet", "This store can't take requests online yet. Please contact the business directly.", "/shop/"+store.Slug, "Back to the store")
			return
		}
		now := time.Now()
		view := inquiryView{Store: store, Product: product}
		fresh := func() { view.Ticket = inquiryTicket(key, store.WorkspaceID, store.Slug, product.ID, now) }
		if !post {
			fresh()
			renderInquiry(w, http.StatusOK, view)
			return
		}

		view.Form = inquiryForm{
			Name:    strings.TrimSpace(r.PostForm.Get("name")),
			Email:   strings.TrimSpace(r.PostForm.Get("email")),
			Phone:   strings.TrimSpace(r.PostForm.Get("phone")),
			Message: strings.TrimSpace(r.PostForm.Get("message")),
		}
		nonce, ok := verifyInquiryTicket(key, r.PostForm.Get("ticket"), store.WorkspaceID, store.Slug, product.ID, now)
		if !ok {
			fresh()
			view.Notice = "This form expired, so nothing was sent. Check your details and send it again."
			renderInquiry(w, http.StatusBadRequest, view)
			return
		}
		view.Ticket = r.PostForm.Get("ticket")
		if r.PostForm.Get("website") != "" {
			// Only automated senders fill the hidden field. Answer as if
			// it worked and store nothing.
			view.Sent = true
			renderInquiry(w, http.StatusOK, view)
			return
		}
		if view.Errors = inquiryProblems(view.Form); len(view.Errors) > 0 {
			renderInquiry(w, http.StatusBadRequest, view)
			return
		}
		inquiryID, repeat, err := repository.CreateServiceInquiry(r.Context(), db, repository.NewInquiry{
			WorkspaceID: store.WorkspaceID, ProductID: product.ID, Name: view.Form.Name, Email: view.Form.Email,
			Phone: view.Form.Phone, Message: view.Form.Message, Token: nonce,
		}, InquiryCaps)
		switch {
		case errors.Is(err, repository.ErrInquiryLimit):
			view.Notice = "Too many requests were sent in the last hour, so this one wasn't sent. Please try again later or contact the business directly."
			renderInquiry(w, http.StatusTooManyRequests, view)
			return
		case err != nil:
			log.Printf("❌ service inquiry workspace=%d product=%d: %v", store.WorkspaceID, product.ID, err)
			view.Notice = "Your request couldn't be sent just now. Nothing was sent. Please try again."
			renderInquiry(w, http.StatusServiceUnavailable, view)
			return
		}
		// Ids only: the customer's contact details stay out of logs.
		log.Printf("service inquiry %d workspace=%d product=%d repeat=%t", inquiryID, store.WorkspaceID, product.ID, repeat)
		if !repeat && mailer != nil {
			go func(workspaceID int, inquiryID int64) {
				ctx, cancel := context.WithTimeout(context.Background(), inquiryAlertTimeout)
				defer cancel()
				lookup := func(ctx context.Context, ws int) (string, error) {
					return repository.InquiryAlertRecipient(ctx, db, ws)
				}
				sendInquiryAlert(ctx, lookup, mailer, baseURL, workspaceID, inquiryID)
			}(store.WorkspaceID, inquiryID)
		}
		view.Sent, view.Repeat = true, repeat
		status := http.StatusCreated
		if repeat {
			status = http.StatusOK
		}
		renderInquiry(w, status, view)
	})
}

// NewServiceInquiriesHandler is the owner's inbox at /online-store/inquiries.
func NewServiceInquiriesHandler(db repository.CommerceDB, loc *time.Location) http.Handler {
	if loc == nil {
		loc = time.UTC
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		if db == nil {
			http.Error(w, "Quote requests are unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost {
			if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
				http.Error(w, "Invalid request origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			id, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
			if err != nil || id <= 0 {
				http.Error(w, "Invalid request", http.StatusBadRequest)
				return
			}
			err = repository.SetServiceInquiryStatus(r.Context(), db, ws, id, r.PostForm.Get("status"))
			if errors.Is(err, pgx.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				log.Printf("❌ inquiry status workspace=%d id=%d: %v", ws, id, err)
				http.Error(w, "That couldn't be saved. Please try again.", http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, "/online-store/inquiries", http.StatusSeeOther)
			return
		}
		var view struct {
			Account   render.AccountBar
			Inquiries []repository.ServiceInquiry
			Closed    bool
		}
		view.Account = accountBar(acct)
		view.Closed = r.URL.Query().Get("show") == "closed"
		list, err := repository.ListServiceInquiries(r.Context(), db, ws, !view.Closed)
		if err != nil {
			log.Printf("❌ list inquiries workspace=%d: %v", ws, err)
			http.Error(w, "Quote requests are unavailable", http.StatusServiceUnavailable)
			return
		}
		for i := range list {
			list[i].CreatedAt = list[i].CreatedAt.In(loc)
		}
		view.Inquiries = list
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = commercePages.ExecuteTemplate(w, "inquiries.html", view)
	})
}

// inquiryAlertTimeout bounds the alert email, which runs after the customer
// already has their answer.
const inquiryAlertTimeout = 20 * time.Second

// inquiryAlertsSkipped counts alerts not sent because the workspace has no
// owner with a verified sign-in email. Only this count is logged.
var inquiryAlertsSkipped atomic.Int64

// sendInquiryAlert emails the workspace owner's verified sign-in address,
// and only that address, that a new quote request is waiting. It never
// receives the customer's details, so neither the email nor the logs can
// carry them; the owner reads the request after signing in. It reports
// whether the email was sent. The request is already stored, so a failed or
// skipped alert loses nothing: it stays in the inbox.
func sendInquiryAlert(ctx context.Context, recipient func(context.Context, int) (string, error), mailer mail.Mailer, baseURL string, workspaceID int, inquiryID int64) bool {
	to, err := recipient(ctx, workspaceID)
	if err != nil {
		log.Printf("❌ service inquiry %d alert: recipient lookup failed workspace=%d", inquiryID, workspaceID)
		return false
	}
	if to == "" {
		log.Printf("service inquiry alerts skipped (no verified owner email): %d", inquiryAlertsSkipped.Add(1))
		return false
	}
	if err := mailer.Send(ctx, composeInquiryAlert(to, baseURL)); err != nil {
		log.Printf("❌ service inquiry %d alert failed workspace=%d", inquiryID, workspaceID)
		return false
	}
	log.Printf("service inquiry %d alert sent workspace=%d", inquiryID, workspaceID)
	return true
}

// composeInquiryAlert is the owner's email: a fixed subject and a link to
// the signed-in inbox, with no customer name, contact details, message or
// Reply-To. The owner replies from the inbox, which shows how the customer
// asked to be reached (phone-only requests included).
func composeInquiryAlert(to, baseURL string) mail.Message {
	body := "A customer sent a quote request through your online store.\n\n" +
		"Sign in to read it and reply:\n" + baseURL + "/online-store/inquiries\n\n" +
		"Nothing was ordered or charged.\n"
	return mail.Message{To: to, Subject: "New quote request", Body: body}
}
