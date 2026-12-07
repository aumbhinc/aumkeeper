package handlers

import (
	"errors"
	"io"
	"log"
	"net/http"

	"aumkeeper/internal/billing"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Billing page messages, chosen by ?msg= / ?err= codes so the page never
// shows arbitrary query text.
var (
	billingNotices = map[string]string{
		"thanks": "Thank you! Your subscription is being activated; this page updates within a minute.",
	}
	billingErrors = map[string]string{
		"forbidden": "Only the workspace owner or an admin can manage billing.",
		"disabled":  "Online payment isn't set up yet. Please contact support to subscribe.",
		"stripe":    "We couldn't reach our payment provider. Please try again in a minute.",
		"noaccount": "There is no billing account yet. Subscribe first.",
	}
)

// BillingHandler serves:
//
//	GET  /billing           plan status and buttons (signed in)
//	POST /billing/checkout  go to Stripe checkout (owners, admins)
//	POST /billing/portal    go to Stripe's billing portal (owners, admins)
//
// Mount it behind RequireWorkspace but not RequireWritable: a workspace
// whose trial has ended must still be able to subscribe.
type BillingHandler struct {
	Renderer *render.Renderer
	Service  *services.BillingService // nil when no database is configured
}

func NewBillingHandler(r *render.Renderer, svc *services.BillingService) *BillingHandler {
	return &BillingHandler{Renderer: r, Service: svc}
}

func (h *BillingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Billing is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())

	switch {
	case r.URL.Path == "/billing" && r.Method == http.MethodGet:
		h.page(w, r, acct)

	case r.URL.Path == "/billing/checkout" && r.Method == http.MethodPost:
		if !acct.CanManageTeam() {
			http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
			return
		}
		url, err := h.Service.CheckoutURL(r.Context(), acct)
		h.redirect(w, r, url, err)

	case r.URL.Path == "/billing/portal" && r.Method == http.MethodPost:
		if !acct.CanManageTeam() {
			http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
			return
		}
		url, err := h.Service.PortalURL(r.Context(), workspaceID(r))
		h.redirect(w, r, url, err)

	case r.URL.Path == "/billing" || r.URL.Path == "/billing/checkout" || r.URL.Path == "/billing/portal":
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

// redirect sends the browser to Stripe, or back to /billing with an error.
func (h *BillingHandler) redirect(w http.ResponseWriter, r *http.Request, url string, err error) {
	switch {
	case err == nil:
		http.Redirect(w, r, url, http.StatusSeeOther)
	case errors.Is(err, services.ErrAlreadySubscribed):
		// Already paying: manage it in the portal instead.
		url, err := h.Service.PortalURL(r.Context(), workspaceID(r))
		if err != nil {
			log.Println("❌ billing portal error:", err)
			http.Redirect(w, r, "/billing?err=stripe", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, url, http.StatusSeeOther)
	case errors.Is(err, services.ErrBillingDisabled):
		http.Redirect(w, r, "/billing?err=disabled", http.StatusSeeOther)
	case errors.Is(err, services.ErrNoBillingAccount):
		http.Redirect(w, r, "/billing?err=noaccount", http.StatusSeeOther)
	default:
		log.Println("❌ billing error:", err)
		http.Redirect(w, r, "/billing?err=stripe", http.StatusSeeOther)
	}
}

func (h *BillingHandler) page(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	view := render.BillingView{
		Enabled:   h.Service.Enabled(),
		CanManage: acct.CanManageTeam(),
		Notice:    billingNotices[r.URL.Query().Get("msg")],
		Error:     billingErrors[r.URL.Query().Get("err")],
	}

	// Read fresh from the database: the plan may have changed (a webhook)
	// since the session's account was loaded.
	sub := domain.Subscription{}
	if acct.Workspace != nil {
		sub = acct.Workspace.Subscription
		if fresh, err := h.Service.Subscription(r.Context(), acct.Workspace.ID); err == nil {
			sub = fresh
		}
	}
	t := now()
	switch sub.Access(t) {
	case domain.AccessReadOnly:
		view.PlanEnded = true
		view.StatusLabel = "Ended"
	case domain.AccessGrace:
		view.PaymentDue, view.Paid = true, true
		view.StatusLabel = "Payment failed"
	default:
		if sub.Status == domain.SubActive {
			view.Paid = true
			view.StatusLabel = "Active"
		} else {
			view.StatusLabel = "Free trial"
			view.TrialDaysLeft = sub.TrialDaysLeft(t)
			view.TrialEndsOn = sub.TrialEndsAt.Format("Jan 2, 2006")
		}
	}
	view.HasPortal = sub.StripeCustomerID != ""

	data := &render.RenderData{
		Title:       "Billing",
		Description: "Your AumKeeper plan",
		Page:        "billing",
		Account:     accountBar(acct),
		Billing:     view,
	}
	data.Auth.UserEmail = acct.User.Email
	h.Renderer.OK(w, "billing", data)
}

// StripeWebhookHandler receives Stripe's webhook events at
// POST /stripe/webhook. It is public: each request is checked against
// Stripe's signature instead of a session.
type StripeWebhookHandler struct {
	Service *services.BillingService
}

func NewStripeWebhookHandler(svc *services.BillingService) *StripeWebhookHandler {
	return &StripeWebhookHandler{Service: svc}
}

func (h *StripeWebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	err = h.Service.HandleWebhook(r.Context(), payload, r.Header.Get("Stripe-Signature"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, billing.ErrBadSignature):
		http.Error(w, "invalid signature", http.StatusBadRequest)
	case errors.Is(err, services.ErrBillingDisabled):
		http.Error(w, "billing not configured", http.StatusServiceUnavailable)
	default:
		// 500 makes Stripe retry later.
		log.Println("❌ stripe webhook error:", err)
		http.Error(w, "try again", http.StatusInternalServerError)
	}
}
