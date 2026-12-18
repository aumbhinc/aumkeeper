package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/billing"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/lifecycle"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// Billing page messages, chosen by ?msg= / ?err= codes so the page never
// shows arbitrary query text.
var (
	billingNotices = map[string]string{
		"thanks":    "Thank you! Your subscription is being activated; this page updates within a minute.",
		"ordered":   "Order placed. We'll contact you to arrange payment, then switch your plan on.",
		"cancelled": "Order cancelled.",
		"aicap":     "AI cap saved. Aum stops for the month when this business reaches it.",
	}
	billingErrors = map[string]string{
		"forbidden":        "Only the workspace owner or an admin can manage billing.",
		"aicap":            "Enter the cap in dollars, like 10 or 12.50, or leave it empty to use your plan's allowance.",
		"disabled":         "Online payment isn't set up yet. Please contact support to subscribe.",
		"stripe":           "We couldn't reach our payment provider. Please try again in a minute.",
		"noaccount":        "There is no billing account yet. Subscribe first.",
		"plan":             "That plan can't be paid online yet. Place an order and pay in person instead.",
		"pending":          "You already have an order waiting. Cancel it first to change it.",
		"checkout_pending": "A card checkout is already open. Return to it or wait up to an hour to choose different terms.",
		"noorder":          "That order is no longer open.",
		"locations":        "Enter how many locations the plan should cover.",
	}
)

// BillingHandler serves:
//
//	GET  /billing           plan status and buttons (signed in)
//	POST /billing/checkout  go to Stripe checkout (owners, admins)
//	POST /billing/portal    go to Stripe's billing portal (owners, admins)
//	POST /billing/order     place an order to pay in person (owners, admins)
//	POST /billing/order/cancel  cancel the open order (owners, admins)
//
// /billing/checkout takes plan (standard or specialist) and, for
// Specialist, locations.
//
// Mount it behind RequireWorkspace but not RequireWritable: a workspace
// whose trial has ended must still be able to subscribe.
type BillingHandler struct {
	Renderer *render.Renderer
	Service  *services.BillingService // nil when no database is configured
	// Entitlements lets the page say what the workspace has now: its
	// complimentary first month of Intelligent with the time left, or Free
	// (#730, #731). Nil leaves the status to the subscription alone.
	Entitlements Entitlements
	// AISpend shows this month's AI spending and lets an owner or admin set
	// a lower cap (#905). Nil hides the card.
	AISpend AISpend
}

// AISpend is the AI spending guard as the billing page uses it
// (*aispend.Guard).
type AISpend interface {
	Usage(ctx context.Context, ws domain.Workspace) (aispend.Usage, error)
	SetOwnerCap(ctx context.Context, ws, userID int, cents *int64) error
}

// WithAISpend sets the AI spending guard the page reports on.
func (h *BillingHandler) WithAISpend(a AISpend) *BillingHandler {
	h.AISpend = a
	return h
}

// WithEntitlements sets where the page reads the workspace's entitlement.
func (h *BillingHandler) WithEntitlements(e Entitlements) *BillingHandler {
	h.Entitlements = e
	return h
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

	// No new purchases during early access. Existing card plans can still be
	// managed, and open orders cancelled.
	if domain.EarlyAccess && r.Method == http.MethodPost && (r.URL.Path == "/billing/checkout" || r.URL.Path == "/billing/order") {
		http.Redirect(w, r, "/billing", http.StatusSeeOther)
		return
	}

	switch {
	case r.URL.Path == "/billing" && r.Method == http.MethodGet:
		h.page(w, r, acct)

	case r.URL.Path == "/billing/checkout" && r.Method == http.MethodPost:
		if !acct.CanManageTeam() {
			http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
			return
		}
		locations, _ := strconv.Atoi(r.PostFormValue("locations"))
		plan := r.PostFormValue("plan")
		if plan == "" {
			plan = domain.PlanStandard
		}
		checkoutURL, err := h.Service.CheckoutURL(r.Context(), acct, plan, locations, r.PostFormValue("quote"))
		if errors.Is(err, services.ErrCheckoutReview) {
			query := url.Values{"review": {plan}, "locations": {strconv.Itoa(locations)}}
			http.Redirect(w, r, "/billing?"+query.Encode()+"#checkout-review", http.StatusSeeOther)
			return
		}
		h.redirect(w, r, checkoutURL, err)

	case r.URL.Path == "/billing/order" && r.Method == http.MethodPost:
		if !acct.CanManageTeam() {
			http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
			return
		}
		h.placeOrder(w, r, acct)

	case r.URL.Path == "/billing/order/cancel" && r.Method == http.MethodPost:
		if !acct.CanManageTeam() {
			http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
			return
		}
		id, _ := strconv.Atoi(r.PostFormValue("id"))
		switch err := h.Service.CancelOrder(r.Context(), workspaceID(r), id); {
		case errors.Is(err, services.ErrOrderNotFound):
			http.Redirect(w, r, "/billing?err=noorder", http.StatusSeeOther)
		case err != nil:
			log.Println("❌ cancel plan order:", err)
			http.Redirect(w, r, "/billing?err=stripe", http.StatusSeeOther)
		default:
			http.Redirect(w, r, "/billing?msg=cancelled", http.StatusSeeOther)
		}

	case r.URL.Path == "/billing/ai-cap" && r.Method == http.MethodPost:
		h.setAICap(w, r, acct)

	case r.URL.Path == "/billing/portal" && r.Method == http.MethodPost:
		if !acct.CanManageTeam() {
			http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
			return
		}
		url, err := h.Service.PortalURL(r.Context(), workspaceID(r))
		h.redirect(w, r, url, err)

	case r.URL.Path == "/billing" || r.URL.Path == "/billing/checkout" || r.URL.Path == "/billing/portal" || r.URL.Path == "/billing/ai-cap" ||
		r.URL.Path == "/billing/order" || r.URL.Path == "/billing/order/cancel":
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
	case errors.Is(err, services.ErrCheckoutPending):
		http.Redirect(w, r, "/billing?err=checkout_pending", http.StatusSeeOther)
	case errors.Is(err, services.ErrPlanUnavailable), errors.Is(err, services.ErrInvalidInput):
		http.Redirect(w, r, "/billing?err=plan", http.StatusSeeOther)
	case errors.As(err, new(services.OrderErrors)):
		http.Redirect(w, r, "/billing?err=locations", http.StatusSeeOther)
	default:
		log.Println("❌ billing error:", err)
		http.Redirect(w, r, "/billing?err=stripe", http.StatusSeeOther)
	}
}

func (h *BillingHandler) placeOrder(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	form := render.BillingOrderForm{
		Plan: r.PostFormValue("plan"), Locations: strings.TrimSpace(r.PostFormValue("locations")),
		ContactName: r.PostFormValue("contact_name"), ContactPhone: r.PostFormValue("contact_phone"),
		Notes: r.PostFormValue("notes"),
	}
	locations, _ := strconv.Atoi(form.Locations)
	_, err := h.Service.PlaceOrder(r.Context(), acct, services.OrderInput{
		Plan: form.Plan, Locations: locations, ContactName: form.ContactName,
		ContactPhone: form.ContactPhone, Notes: form.Notes,
	})
	var oe services.OrderErrors
	switch {
	case errors.As(err, &oe):
		h.render(w, r, acct, http.StatusUnprocessableEntity, form, oe)
	case errors.Is(err, services.ErrOrderPending):
		http.Redirect(w, r, "/billing?err=pending", http.StatusSeeOther)
	case err != nil:
		log.Println("❌ place plan order:", err)
		http.Redirect(w, r, "/billing?err=stripe", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/billing?msg=ordered", http.StatusSeeOther)
	}
}

func (h *BillingHandler) page(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	h.render(w, r, acct, http.StatusOK, render.BillingOrderForm{Plan: domain.PlanStandard, Locations: "1"}, nil)
}

func money(cents int) string { return render.USD(float64(cents) / 100) }

// wholeDollars formats cents without cents when whole: 6900 → "$69".
func wholeDollars(cents int) string {
	return strings.TrimSuffix(money(cents), ".00")
}

func recurringTotal(rate domain.BillingRate, quantity int) string {
	return money(rate.TotalCents(quantity)) + "/" + string(rate.Interval)
}

func (h *BillingHandler) render(w http.ResponseWriter, r *http.Request, acct domain.Account, status int, form render.BillingOrderForm, errs map[string]string) {
	view := render.BillingView{
		OrderForm: form, OrderErrors: errs, IsAdmin: h.Service.IsAdmin(acct.User.Email),
		Enabled:   h.Service.Enabled(),
		CanManage: acct.CanManageTeam(),
		Notice:    billingNotices[r.URL.Query().Get("msg")],
		Error:     billingErrors[r.URL.Query().Get("err")],
	}
	if h.AISpend != nil && acct.Workspace != nil && view.CanManage {
		if u, err := h.AISpend.Usage(r.Context(), *acct.Workspace); err != nil {
			log.Printf("⚠️ AI usage workspace=%d: %v", acct.Workspace.ID, err)
		} else {
			view.AIUsage = aiUsageView(u)
		}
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
		} else if domain.EarlyAccess || (sub.Status == domain.SubTrialing && t.Before(sub.TrialEndsAt)) {
			view.StatusLabel = "Free trial"
			if domain.EarlyAccess {
				view.StatusLabel = "Early access"
			}
			view.TrialDaysLeft = sub.TrialDaysLeft(t)
			view.TrialEndsOn = sub.TrialEndsAt.Format("Jan 2, 2006")
		} else {
			// Free forever (#730): an ended trial or plan is Free, not locked.
			view.StatusLabel = "Free"
			view.OnFree = true
		}
	}
	if plan, ok := domain.PlanByKey(domain.PlanIntelligent); ok {
		view.IntelligentPrice = wholeDollars(plan.Rate.UnitCents) + "/" + string(plan.Rate.Interval)
	}
	// What the workspace has now comes from its entitlement, the same
	// answer the server enforces (#730): the complimentary first month of
	// Intelligent with its end, or Free. Early access keeps its own wording
	// until it ends, because nothing runs out while it is on.
	if h.Entitlements != nil && acct.Workspace != nil && !view.Paid && !view.PlanEnded && !domain.EarlyAccess {
		ws := *acct.Workspace
		ws.Subscription = sub
		ent, err := h.Entitlements.For(r.Context(), ws)
		switch {
		case err != nil:
			// Keep the subscription's own status rather than guess.
			log.Printf("❌ billing entitlement workspace=%d: %v", ws.ID, err)
		case ent.Source == domain.SourceIntro && ent.IntroDaysLeft(t) > 0:
			view.StatusLabel = "Free · Intelligent included"
			view.OnFree = true
			view.TrialDaysLeft, view.TrialEndsOn = 0, ""
			view.IntroDaysLeft = ent.IntroDaysLeft(t)
			view.IntroEndsOn = ent.IntroEndsAt.In(config.BusinessLocation(r.Context(), time.UTC)).Format("Jan 2, 2006")
		case ent.Tier == domain.TierFree:
			view.StatusLabel = "Free"
			view.OnFree = true
			view.TrialDaysLeft, view.TrialEndsOn = 0, ""
		}
	}
	view.HasPortal = sub.StripeCustomerID != ""
	view.CardSubscriptionOpen = sub.CardSubscriptionOpen()
	if view.Paid {
		if plan, ok := domain.PlanByKey(sub.Plan); ok {
			view.CurrentPlan = plan.Name
			view.Locations = max(1, sub.Locations)
			if sub.Rate.UnitCents > 0 {
				view.CurrentTotal = recurringTotal(sub.Rate, view.Locations)
			}
		}
		if sub.PaymentMethod == domain.PayInPerson {
			view.PayInPerson = true
			if sub.PaidThrough != nil {
				view.PaidThrough = sub.PaidThrough.Format("Jan 2, 2006")
			}
		}
	}
	for _, p := range domain.Plans {
		view.Plans = append(view.Plans, render.BillingPlan{
			Key: p.Key, Name: p.Name, Price: wholeDollars(p.Rate.UnitCents), Interval: string(p.Rate.Interval), PerLocation: p.PerLocation,
			Summary: p.Summary, Includes: p.Includes, CardEnabled: p.Available() && h.Service.CardEnabled(p.Key),
			Current: view.Paid && sub.Plan == p.Key, ComingSoon: !p.Available(),
		})
	}
	q := r.URL.Query()
	if key := q.Get("review"); key != "" && !domain.EarlyAccess {
		switch {
		case !view.CanManage:
			view.Error = billingErrors["forbidden"]
		case !view.Paid && !view.CardSubscriptionOpen:
			locations, _ := strconv.Atoi(q.Get("locations"))
			quote, err := h.Service.CheckoutQuote(key, locations)
			var invalid services.OrderErrors
			switch {
			case err == nil:
				plan := quote.Plan
				view.Quote = &render.BillingQuote{Plan: plan.Key, Name: plan.Name, Locations: quote.Locations,
					Total:       money(plan.TotalCents(quote.Locations)) + "/" + string(plan.Rate.Interval),
					PerLocation: plan.PerLocation, Confirmation: quote.Confirmation()}
			case errors.As(err, &invalid):
				view.Error = invalid["locations"]
			case errors.Is(err, services.ErrBillingDisabled):
				view.Error = billingErrors["disabled"]
			default:
				view.Error = billingErrors["plan"]
			}
		}
	}
	if acct.Workspace != nil {
		if o, err := h.Service.PendingOrder(r.Context(), acct.Workspace.ID); err != nil {
			log.Println("❌ pending plan order:", err)
		} else if o != nil {
			view.Pending = planOrderRow(*o)
		}
	}

	data := &render.RenderData{
		Title:       "Billing",
		Description: "Your AumKeeper plan",
		Page:        "billing",
		Account:     accountBar(acct),
		Billing:     view,
	}
	data.Auth.UserEmail = acct.User.Email
	h.Renderer.RenderStatus(w, status, "billing", data)
}

// planOrderRow formats an order for display.
func planOrderRow(o domain.PlanOrder) *render.BillingOrder {
	row := &render.BillingOrder{
		ID: o.ID, Business: o.WorkspaceName, Plan: o.Plan, Locations: o.Locations,
		Contact: o.ContactName, Phone: o.ContactPhone, Notes: o.Notes, PlacedBy: o.CreatedByEmail,
		Placed: o.CreatedAt.Format("Jan 2, 2006"), Status: o.Status, PeriodsPaid: o.PeriodsPaid,
		Interval: string(o.Rate.Interval), Total: recurringTotal(o.Rate, o.Locations),
		ActivatedBy: o.ActivatedBy,
	}
	if plan, ok := domain.PlanByKey(o.Plan); ok {
		row.Plan = plan.Name
	}
	if o.LaunchOffer {
		row.LaunchOffer, row.LaunchMonths = true, domain.LaunchOfferMonths
		row.Total = money(o.StartFeeCents) + " start fee"
	}
	if o.ActivatedAt != nil {
		row.Activated = o.ActivatedAt.Format("Jan 2, 2006")
	}
	return row
}

// AdminBillingHandler is for AumKeeper's own staff (BillingConfig's
// AdminEmails): it lists "pay in person" orders from every workspace and
// activates them once paid. Everyone else gets 404.
//
//	GET  /admin/billing                        orders, open first
//	POST /admin/billing/orders/{id}/activate   activate paid billing periods
//
// Mount it behind RequireWorkspace (a signed-in user).
type AdminBillingHandler struct {
	Renderer *render.Renderer
	Service  *services.BillingService
	// Notices sends the notice before pricing starts (#1086). nil hides it.
	Notices *lifecycle.PricingNotifier
}

func NewAdminBillingHandler(r *render.Renderer, svc *services.BillingService) *AdminBillingHandler {
	return &AdminBillingHandler{Renderer: r, Service: svc}
}

// WithPricingNotice adds the pricing notice to the page:
//
//	POST /admin/billing/pricing-notice   send it (date and typed phrase)
func (h *AdminBillingHandler) WithPricingNotice(n *lifecycle.PricingNotifier) *AdminBillingHandler {
	h.Notices = n
	return h
}

func (h *AdminBillingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if h.Service == nil || !ok || !h.Service.IsAdmin(acct.User.Email) {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.URL.Path == "/admin/billing" && r.Method == http.MethodGet:
		view := render.BillingAdminView{}
		if msg := r.URL.Query().Get("activated"); msg != "" {
			view.Notice = "Order activated. Paid through " + msg + "."
		}
		if r.URL.Query().Get("err") == "periods" {
			view.Error = "Enter 1 to 24 billing periods."
		} else if r.URL.Query().Get("err") == "noorder" {
			view.Error = "That order is no longer open."
		}
		orders, err := h.Service.AdminOrders(r.Context())
		if err != nil {
			log.Println("❌ admin plan orders:", err)
			view.Error = "Orders can't be loaded right now."
		}
		for _, o := range orders {
			view.Orders = append(view.Orders, *planOrderRow(o))
		}
		h.pricingNotice(r, &view)
		data := &render.RenderData{Title: "Plan orders", Page: "billing_admin", Account: accountBar(acct), BillingAdmin: view}
		data.Auth.UserEmail = acct.User.Email
		h.Renderer.OK(w, "billing_admin", data)

	case r.Method == http.MethodPost && r.URL.Path == "/admin/billing/pricing-notice" && h.Notices != nil:
		sent, failed, err := h.Notices.Send(r.Context(), r.PostFormValue("effective_on"), r.PostFormValue("confirm"), acct.User.Email)
		switch {
		case errors.Is(err, lifecycle.ErrPricingNoticePhrase):
			http.Redirect(w, r, "/admin/billing?notice_err=phrase#pricing-notice", http.StatusSeeOther)
		case errors.Is(err, lifecycle.ErrPricingNoticeDate):
			http.Redirect(w, r, "/admin/billing?notice_err=date#pricing-notice", http.StatusSeeOther)
		case errors.Is(err, lifecycle.ErrPricingNoticeOff):
			http.Redirect(w, r, "/admin/billing?notice_err=off#pricing-notice", http.StatusSeeOther)
		case err != nil:
			log.Println("❌ pricing notice:", err)
			http.Redirect(w, r, fmt.Sprintf("/admin/billing?notice_sent=%d&notice_failed=%d&notice_err=stopped#pricing-notice", sent, failed), http.StatusSeeOther)
		default:
			http.Redirect(w, r, fmt.Sprintf("/admin/billing?notice_sent=%d&notice_failed=%d#pricing-notice", sent, failed), http.StatusSeeOther)
		}

	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/admin/billing/orders/") &&
		strings.HasSuffix(r.URL.Path, "/activate"):
		id, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/admin/billing/orders/"), "/activate"))
		rawPeriods, interval := r.PostFormValue("periods"), domain.BillingInterval(r.PostFormValue("interval"))
		if rawPeriods == "" && interval == "" {
			// A form opened before the upgrade described monthly terms.
			rawPeriods, interval = r.PostFormValue("months"), domain.BillingMonth
		}
		periods, _ := strconv.Atoi(rawPeriods)
		_, through, err := h.Service.ActivateOrder(r.Context(), acct.User, id, periods, interval)
		switch {
		case errors.As(err, new(services.OrderErrors)):
			http.Redirect(w, r, "/admin/billing?err=periods", http.StatusSeeOther)
		case errors.Is(err, services.ErrOrderNotFound):
			http.Redirect(w, r, "/admin/billing?err=noorder", http.StatusSeeOther)
		case err != nil:
			log.Println("❌ activate plan order:", err)
			http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
		default:
			http.Redirect(w, r, fmt.Sprintf("/admin/billing?activated=%s", through.Format("Jan+2,+2006")), http.StatusSeeOther)
		}
	default:
		http.NotFound(w, r)
	}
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
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "webhook too large", http.StatusRequestEntityTooLarge)
			return
		}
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

// aiFeatureNames are what the AI spending card calls each feature.
var aiFeatureNames = map[string]string{
	"command":        "Aum command bar",
	"product_photo":  "Products from photos",
	"invoice_photo":  "Invoices from photos",
	"guide":          "Field help",
	"planner":        "Aum session planning",
	"website_helper": "Website helper",
	"aum":            "Aum",
}

func dollars(cents int64) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) }

func aiUsageView(u aispend.Usage) *render.AIUsageView {
	v := &render.AIUsageView{Spent: dollars(u.SpentCents), Cap: dollars(u.CapCents), PlanCap: dollars(u.PlanCapCents),
		Stopped: u.PlatformStopped, AtCap: u.SpentCents >= u.CapCents}
	if u.CapCents > 0 {
		v.Percent = int(min(100, u.SpentCents*100/u.CapCents))
	} else if u.SpentCents > 0 {
		v.Percent = 100
	}
	if u.OwnerCapCents != nil {
		v.OwnerCap = fmt.Sprintf("%d.%02d", *u.OwnerCapCents/100, *u.OwnerCapCents%100)
	}
	for _, f := range u.Features {
		name := aiFeatureNames[f.Feature]
		if name == "" {
			name = f.Feature
		}
		v.Features = append(v.Features, render.AIFeatureUse{Name: name, Calls: f.Calls, Cost: dollars(f.Cents)})
	}
	return v
}

// parseDollars reads "12", "12.5" or "12.50" as cents.
func parseDollars(s string) (int64, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "$")
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" || len(whole) > 7 || len(frac) > 2 {
		return 0, false
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w < 0 {
		return 0, false
	}
	var f int64
	if frac != "" {
		if f, err = strconv.ParseInt(frac, 10, 64); err != nil || f < 0 {
			return 0, false
		}
		if len(frac) == 1 {
			f *= 10
		}
	}
	return w*100 + f, true
}

// setAICap handles POST /billing/ai-cap (#905): an owner or admin sets the
// business's own monthly AI cap, or clears it with an empty field.
func (h *BillingHandler) setAICap(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if h.AISpend == nil || acct.Workspace == nil {
		http.NotFound(w, r)
		return
	}
	if !acct.CanManageTeam() {
		http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
		return
	}
	var cents *int64
	if v := strings.TrimSpace(r.PostFormValue("cap_dollars")); v != "" {
		c, ok := parseDollars(v)
		if !ok {
			http.Redirect(w, r, "/billing?err=aicap#ai-usage", http.StatusSeeOther)
			return
		}
		cents = &c
	}
	switch err := h.AISpend.SetOwnerCap(r.Context(), acct.Workspace.ID, acct.User.ID, cents); {
	case errors.Is(err, aispend.ErrNotManager):
		http.Redirect(w, r, "/billing?err=forbidden", http.StatusSeeOther)
	case err != nil:
		log.Printf("❌ set AI cap workspace=%d: %v", acct.Workspace.ID, err)
		http.Redirect(w, r, "/billing?err=aicap#ai-usage", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/billing?msg=aicap#ai-usage", http.StatusSeeOther)
	}
}

// pricingNotice fills the pricing notice section: counts, the outcome of
// the last send and a preview of the email. It never sends.
func (h *AdminBillingHandler) pricingNotice(r *http.Request, view *render.BillingAdminView) {
	n := h.Notices
	if n == nil {
		return
	}
	q := r.URL.Query()
	if s := q.Get("notice_sent"); s != "" {
		view.Notice = fmt.Sprintf("Pricing notice: %s accepted by the mail server, %s failed.", s, q.Get("notice_failed"))
	}
	switch q.Get("notice_err") {
	case "phrase":
		view.Error = "Nothing was sent. Type the confirmation phrase exactly."
	case "date":
		view.Error = "Nothing was sent. Choose the day pricing starts, at least 14 days from today."
	case "off":
		view.Error = "Nothing was sent. Email is not set up here."
	case "stopped":
		view.Error = "The send stopped part way. The counts below show where it stands; sending again continues with the rest."
	}
	now := time.Now()
	if n.Now != nil {
		now = n.Now()
	}
	loc := n.Loc
	if loc == nil {
		loc = time.UTC
	}
	preview := n.Compose(lifecycle.PricingNoticeCandidate{BusinessName: "Example Market", Recipient: "the person who created each business"},
		now.In(loc).AddDate(0, 0, 30))
	pv := &render.PricingNoticeView{
		Ready: n.Ready(), Earliest: n.EarliestEffectiveOn().Format("2006-01-02"), Confirm: lifecycle.PricingNoticeConfirm,
		PreviewTo: preview.To, PreviewTitle: preview.Subject + " (the date is the one you choose)", PreviewBody: preview.Body,
	}
	sum, err := n.Store.PricingNoticeSummary(r.Context())
	if err != nil {
		log.Println("❌ pricing notice summary:", err)
		view.Error = "The pricing notice counts can't be loaded right now."
	} else {
		pv.Businesses, pv.Notified, pv.Owed, pv.FailedOnly, pv.NoRecipient, pv.InProgress =
			sum.Businesses, sum.Notified, sum.Owed, sum.FailedOnly, sum.NoRecipient, sum.InProgress
		if sum.LastSentAt != nil {
			pv.LastSent = sum.LastSentAt.In(loc).Format("Jan 2, 2006 3:04 PM")
		}
		pv.Announced = strings.Join(sum.EffectiveOns, ", ")
	}
	view.PricingNotice = pv
}
