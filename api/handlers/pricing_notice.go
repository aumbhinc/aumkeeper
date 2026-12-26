package handlers

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/lifecycle"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// maxNoticesPerSend bounds one send so a single request cannot run for long.
const maxNoticesPerSend = 200

// PricingNoticeHandler is AumKeeper staff's page for the pricing notice that
// the site promises existing businesses ("We'll email you before any pricing
// starts", #145, Founder Executive Order 021). Only ADMIN_EMAILS get in;
// everyone else, including owners of businesses, gets 404. It reads across
// businesses on purpose and never changes early access or any price.
//
//	GET  /admin/pricing-notice              status, readiness, preview, businesses
//	POST /admin/pricing-notice/send         email the notice to the creators of the chosen businesses
//	POST /admin/pricing-notice/test         email the notice for one business to the signed-in admin only
//	POST /admin/pricing-notice/sales-test   email a short test to the sales address
//
// Mount it behind RequireWorkspaceOrPlatformAdmin (the workspace may be nil).
type PricingNoticeHandler struct {
	Renderer *render.Renderer
	Store    *repository.PricingNoticeStore
	Billing  *services.BillingService
	Mail     mail.Mailer
	// Support is where questions about the notice go ("" for the default).
	Support string
	// Loc decides which calendar day a notice is sent on.
	Loc *time.Location
	Now func() time.Time
}

func NewPricingNoticeHandler(r *render.Renderer, store *repository.PricingNoticeStore, billing *services.BillingService, m mail.Mailer) *PricingNoticeHandler {
	return &PricingNoticeHandler{Renderer: r, Store: store, Billing: billing, Mail: m, Loc: time.UTC, Now: time.Now}
}

const pricingNoticePath = "/admin/pricing-notice"

func (h *PricingNoticeHandler) mailReady() bool {
	if h.Mail == nil {
		return false
	}
	_, off := h.Mail.(mail.Disabled)
	return !off
}

func (h *PricingNoticeHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *PricingNoticeHandler) loc() *time.Location {
	if h.Loc != nil {
		return h.Loc
	}
	return time.UTC
}

func (h *PricingNoticeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	acct, ok := AccountFrom(r.Context())
	if h.Billing == nil || !ok || !h.Billing.IsAdmin(acct.User.Email) {
		http.NotFound(w, r)
		return
	}
	if h.Store == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == pricingNoticePath:
		h.page(w, r, acct)
	case r.Method == http.MethodPost && r.URL.Path == pricingNoticePath+"/send":
		h.send(w, r, acct)
	case r.Method == http.MethodPost && r.URL.Path == pricingNoticePath+"/test":
		h.test(w, r, acct)
	case r.Method == http.MethodPost && r.URL.Path == pricingNoticePath+"/sales-test":
		h.salesTest(w, r)
	default:
		http.NotFound(w, r)
	}
}

var pricingNoticeErrors = map[string]string{
	"confirm":   "Nothing was sent. Type SEND in the box to confirm.",
	"mail":      "Nothing was sent. Outgoing email is not configured.",
	"none":      "Nothing was sent. Choose at least one business.",
	"toomany":   "Nothing was sent. Choose at most " + strconv.Itoa(maxNoticesPerSend) + " businesses at a time.",
	"testfail":  "The test email could not be sent.",
	"nobiz":     "That business was not found.",
	"nosales":   "Nothing was sent. No sales address is configured.",
	"salesfail": "The test email to the sales address could not be sent.",
	"failed":    "Something went wrong. Nothing more was sent.",
}

func atoiQuery(q url.Values, key string) int {
	n, _ := strconv.Atoi(q.Get(key))
	return max(0, min(n, 100000))
}

func (h *PricingNoticeHandler) page(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	ctx := r.Context()
	q := r.URL.Query()
	view := render.PricingNoticeView{
		EarlyAccess:          domain.EarlyAccess,
		NoticeDays:           domain.PricingNoticeDays,
		SalesAddressSet:      h.Billing.SalesEmail() != "",
		AdminAddresses:       h.Billing.AdminCount(),
		MailConfigured:       h.mailReady(),
		CardCheckoutOff:      !h.Billing.CardEnabled(domain.PlanStandard) && !h.Billing.CardEnabled(domain.PlanSpecialist),
		SpecialistComingSoon: domain.SpecialistComingSoon,
		Error:                pricingNoticeErrors[q.Get("err")],
	}
	switch {
	case q.Has("sent"):
		view.Notice = pricingNoticeResult(atoiQuery(q, "sent"), atoiQuery(q, "already"), atoiQuery(q, "failed"), atoiQuery(q, "skipped"))
	case q.Get("test") == "ok":
		view.Notice = "Test email sent to your own address. Nothing was recorded."
	case q.Get("salestest") == "ok":
		view.Notice = "Test email sent to the sales address. Nothing was recorded."
	}
	if d, err := h.Store.LatestPricingStart(ctx); err != nil {
		log.Println("❌ pricing notice latest start:", err)
		view.Error = "The notice status can't be loaded right now."
	} else if d != nil {
		view.MayEndOn = lifecycle.PricingStartLabel(*d)
	}
	if p, err := h.Store.Preview(ctx); err != nil {
		log.Println("❌ pricing notice preview:", err)
	} else {
		view.PreviewLoaded = true
		view.TotalBusinesses, view.OnPaidPlan, view.InPersonPastGrace = p.TotalBusinesses, p.OnPaidPlan, p.InPersonPastGrace
		view.InComplimentary, view.OnFree = p.InComplimentaryMonth, p.OnFree
		view.TrialEndingEmails, view.TrialEndedEmails = p.TrialEndingEmails, p.TrialEndedEmails
		view.OrdersWaiting, view.OrdersActivated = p.OrdersWaitingPayment, p.OrdersActivated
	}
	businesses, err := h.Store.Businesses(ctx)
	if err != nil {
		log.Println("❌ pricing notice businesses:", err)
		view.Error = "The businesses can't be loaded right now."
	}
	for _, b := range businesses {
		row := render.PricingNoticeRow{
			ID: b.WorkspaceID, Name: b.Name, Created: b.CreatedAt.In(h.loc()).Format("Jan 2, 2006"),
			Creator: b.CreatorEmail, Unclaimed: b.Unclaimed,
		}
		if b.NoticeSentAt != nil && b.PricingStartsOn != nil {
			row.Sent = "Notice sent " + b.NoticeSentAt.In(h.loc()).Format("Jan 2, 2006") +
				"; pricing starts " + b.PricingStartsOn.Format("Jan 2, 2006")
		}
		row.CanSelect = row.Sent == "" && !b.Unclaimed && b.CreatorEmail != ""
		view.Businesses = append(view.Businesses, row)
	}
	data := &render.RenderData{Title: "Pricing notice", Page: "pricing_notice", Account: accountBar(acct), PricingNotice: view}
	data.Auth.UserEmail = acct.User.Email
	h.Renderer.OK(w, "pricing_notice", data)
}

func pricingNoticeResult(sent, already, failed, skipped int) string {
	s := strconv.Itoa(sent) + " sent, " + strconv.Itoa(already) + " already notified, " + strconv.Itoa(failed) + " failed."
	if skipped > 0 {
		s += " " + strconv.Itoa(skipped) + " not eligible (no owner email, or not yet claimed)."
	}
	return s
}

func redirectPricingNotice(w http.ResponseWriter, r *http.Request, q url.Values) {
	target := pricingNoticePath
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func pricingNoticeErr(w http.ResponseWriter, r *http.Request, code string) {
	redirectPricingNotice(w, r, url.Values{"err": {code}})
}

// send emails the notice to the creator of each chosen business. Each send
// is claimed first, so a business is never emailed twice, and the claim is
// released when the email fails so the business can be chosen again.
func (h *PricingNoticeHandler) send(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(r.PostForm.Get("confirm")) != "SEND" {
		pricingNoticeErr(w, r, "confirm")
		return
	}
	if !h.mailReady() {
		pricingNoticeErr(w, r, "mail")
		return
	}
	var ids []int
	for _, v := range r.PostForm["ws"] {
		if id, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 0:
		pricingNoticeErr(w, r, "none")
		return
	case len(ids) > maxNoticesPerSend:
		pricingNoticeErr(w, r, "toomany")
		return
	}
	// The recipients come from the database, never from the form.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	businesses, err := h.Store.Businesses(ctx)
	if err != nil {
		log.Println("❌ pricing notice send: load businesses:", err)
		pricingNoticeErr(w, r, "failed")
		return
	}
	byID := make(map[int]repository.PricingNoticeBusiness, len(businesses))
	for _, b := range businesses {
		byID[b.WorkspaceID] = b
	}
	slices.Sort(ids)
	var sent, already, failed, skipped int
	for _, id := range ids {
		b, found := byID[id]
		if !found || b.Unclaimed || b.CreatorEmail == "" {
			skipped++
			continue
		}
		if b.NoticeSentAt != nil {
			already++
			continue
		}
		now := h.now()
		startsOn := domain.PricingStartsOn(now, h.loc())
		claimed, err := h.Store.ClaimNotice(ctx, id, acct.User.ID, now, startsOn)
		if err != nil {
			log.Printf("❌ pricing notice for workspace %d: %v", id, err)
			failed++
			continue
		}
		if !claimed {
			already++
			continue
		}
		msg := lifecycle.ComposePricingNotice(lifecycle.PricingNotice{To: b.CreatorEmail, BusinessName: b.Name, StartsOn: startsOn, Currency: b.Currency}, h.Support)
		if err := h.Mail.Send(ctx, msg); err != nil {
			log.Printf("❌ pricing notice email for workspace %d: %v", id, err)
			if rerr := h.Store.ReleaseNotice(ctx, id); rerr != nil {
				log.Printf("❌ release pricing notice claim for workspace %d: %v", id, rerr)
			}
			failed++
			continue
		}
		log.Printf("📧 pricing notice sent for workspace %d", id)
		sent++
	}
	redirectPricingNotice(w, r, url.Values{
		"sent": {strconv.Itoa(sent)}, "already": {strconv.Itoa(already)},
		"failed": {strconv.Itoa(failed)}, "skipped": {strconv.Itoa(skipped)},
	})
}

// test sends the notice for one business to the signed-in admin only, with
// "[Test] " in front of the subject, and records nothing.
func (h *PricingNoticeHandler) test(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	if !h.mailReady() {
		pricingNoticeErr(w, r, "mail")
		return
	}
	id, _ := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("ws")))
	businesses, err := h.Store.Businesses(r.Context())
	if err != nil {
		log.Println("❌ pricing notice test: load businesses:", err)
		pricingNoticeErr(w, r, "failed")
		return
	}
	i := slices.IndexFunc(businesses, func(b repository.PricingNoticeBusiness) bool { return b.WorkspaceID == id })
	if i < 0 {
		pricingNoticeErr(w, r, "nobiz")
		return
	}
	startsOn := domain.PricingStartsOn(h.now(), h.loc())
	msg := lifecycle.ComposePricingNotice(lifecycle.PricingNotice{To: acct.User.Email, BusinessName: businesses[i].Name, StartsOn: startsOn, Currency: businesses[i].Currency}, h.Support)
	msg.Subject = "[Test] " + msg.Subject
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	if err := h.Mail.Send(ctx, msg); err != nil {
		log.Println("❌ pricing notice test email:", err)
		pricingNoticeErr(w, r, "testfail")
		return
	}
	redirectPricingNotice(w, r, url.Values{"test": {"ok"}})
}

// salesTest sends a short test message to the configured sales address, so
// staff can confirm it is delivered. It records nothing.
func (h *PricingNoticeHandler) salesTest(w http.ResponseWriter, r *http.Request) {
	to := h.Billing.SalesEmail()
	switch {
	case to == "":
		pricingNoticeErr(w, r, "nosales")
		return
	case !h.mailReady():
		pricingNoticeErr(w, r, "mail")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	err := h.Mail.Send(ctx, mail.Message{
		To:      to,
		Subject: "Test: plan orders will be sent to this address",
		Body:    "This is a test from the AumKeeper admin pricing notice page.\n\nWhen a business places a plan order, the order notice is sent to this address. If you can read this, delivery works.\n\nNothing was recorded and no business was contacted.\n",
	})
	if err != nil {
		log.Println("❌ sales address test email:", err)
		pricingNoticeErr(w, r, "salesfail")
		return
	}
	redirectPricingNotice(w, r, url.Values{"salestest": {"ok"}})
}
