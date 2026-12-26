package handlers

import (
	"aumkeeper/internal/currency"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupexpiry"
	"aumkeeper/internal/pickupmail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

const PickupQueuePath = "/orders/pickups"

type PickupQueueHandler struct {
	renderer *render.Renderer
	repo     *repository.PickupWorkflowRepository
	mailer   mail.Mailer
	loc      *time.Location
	baseURL  string
}

func NewPickupQueueHandler(renderer *render.Renderer, repo *repository.PickupWorkflowRepository, mailer mail.Mailer, loc *time.Location) *PickupQueueHandler {
	return &PickupQueueHandler{renderer: renderer, repo: repo, mailer: mailer, loc: loc}
}

// WithBaseURL sets the app address used for links in resent emails.
func (h *PickupQueueHandler) WithBaseURL(baseURL string) *PickupQueueHandler {
	h.baseURL = baseURL
	return h
}

func (h *PickupQueueHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	account, ok := AccountFrom(r.Context())
	if !ok || !account.CanManageTeam() || account.Workspace == nil {
		http.Error(w, "Only owners and admins can manage pickup orders.", http.StatusForbidden)
		return
	}
	if h.repo == nil {
		http.Error(w, "The pickup queue is unavailable.", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost {
		h.apply(w, r, account)
		return
	}
	h.show(w, r, account.Workspace.ID)
}

func (h *PickupQueueHandler) show(w http.ResponseWriter, r *http.Request, workspaceID int) {
	data := &render.RenderData{Title: "Pickup queue", Page: "orders", Account: accountFor(r)}
	view := &data.PickupQueue
	switch r.URL.Query().Get("notice") {
	case "sent":
		view.Notice = "Ready email sent."
	case "unconfirmed":
		view.Error = "Email delivery could not be confirmed. Contact the customer directly if needed."
	case "queued":
		view.Notice = "The email server didn't answer, so the email is queued. We'll keep trying and show it here if it fails."
	case "resent":
		view.Notice = "Email sent again."
	case "failed":
		view.Error = "The email couldn't be delivered. Contact the customer directly."
	case "changed":
		view.Error = "This order changed since the page loaded. Review its current status and try again."
	case "done":
		view.Notice = "Already done: that step was recorded earlier. Nothing changed."
	case "reused":
		view.Error = "That form was already used for a different step on this order, so nothing changed. Review its current status and try again."
	case "unpaid":
		view.Error = "This order still has money owed. Record the payment first, or hand it over unpaid with a reason."
	case "reason":
		view.Error = "Give a reason (up to 300 characters), and for accepting, minutes until ready (1 to 1440)."
	case "revoked":
		view.Notice = "The customer's order link no longer works. They can ask the store's order page for a new one with their order number and email."
	case "nolink":
		view.Notice = "That order has no working link to revoke."
	case "invoiced":
		view.Error = "This order has an invoice, so it can't be declined. Void the invoice first, or decline it with \"Reverse payments\"."
	case "graceopen":
		view.Error = "This order is not a no-show yet: it must be ready, and the grace period after ready must have ended."
	case "noreverse":
		view.Error = "The payments on this order can't be reversed today (the cash drawer is closed or the sale is already posted). Nothing changed."
	case "paid":
		view.Notice = "Payment recorded and order handed over."
	case "balance":
		view.Error = "The amount owed on this order changed since the page loaded, so no payment was recorded. Check the amount and try again."
	case "drawerclosed":
		view.Error = "Today's cash drawer is closed, so no payment was recorded. Reopen the drawer, or record the payment on the invoice."
	case "booksclosed":
		view.Error = "The books are closed for today's date, so this step could not be recorded. Nothing changed."
	case "method":
		view.Error = "Choose cash or card, then try again. Nothing changed."
	}
	rows, err := h.repo.Queue(r.Context(), workspaceID)
	if err != nil {
		log.Printf("pickup queue load: %v", err)
		view.Error = "Pickup orders could not be loaded. Please try again."
		h.renderer.RenderStatus(w, http.StatusServiceUnavailable, "pickup_queue", data)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.loc)
	for _, row := range rows {
		item := pickupQueueRow(row, loc, h.mailer != nil, businessCurrency(r))
		if row.Stage == "collected" || row.Stage == "cancelled" {
			view.Recent = append(view.Recent, item)
		} else {
			view.Active = append(view.Active, item)
		}
	}
	h.renderer.OK(w, "pickup_queue", data)
}

func pickupQueueRow(row repository.PickupWorkflow, loc *time.Location, mailEnabled bool, money currency.Currency) render.PickupQueueRow {
	date := func(value *time.Time) string {
		if value == nil {
			return ""
		}
		return value.In(loc).Format("Jan 2, 3:04 PM MST")
	}
	// With automatic cancelling off nothing keeps a deadline, so none is stated.
	if !pickupexpiry.Enabled(os.Getenv) {
		row.CancelsAt, row.Times.AcceptBy = nil, nil
	}
	item := render.PickupQueueRow{
		Version: row.Version, Event: newPickupEventKey(), Declined: row.DeclineReason,
		EstimateAt: date(row.EstimateAt), CancelsAt: date(row.CancelsAt),
		ID: row.OrderID, InvoiceID: row.InvoiceID, TaskID: row.TaskID, Code: domain.Order{Number: row.Number}.Code(),
		Customer: row.Customer, Stage: row.Stage, Details: row.Details, CheckoutEmail: row.CheckoutEmail, Due: money.Format(row.Due), Outstanding: row.Due > 0,
		DueCents: int64(math.Round(row.Due * 100)), Items: row.Items, Note: row.Note,
		PreparingAt: date(row.PreparingAt), ReadyAt: date(row.ReadyAt), CollectedAt: date(row.CollectedAt),
		CanNotify: row.Stage == "ready" && row.CanNotify && mailEnabled,
		CanResend: row.FailedMail > 0 && mailEnabled,
	}
	if row.UnpaidCents != nil {
		item.UnpaidHandoff = money.Cents(int64(*row.UnpaidCents))
	}
	if row.Stage != "collected" && row.Stage != "cancelled" {
		item.PickupTime = pickupTimeLabel(row.Times.Slot, loc)
	}
	// A deadline from the store's own rules (#1556) is kept as it is.
	if item.CancelsAt == "" && row.Stage == "new" {
		item.CancelsAt = date(row.Times.AcceptBy)
	}
	switch row.Stage {
	case "new":
		item.Status, item.CanAccept = "New: accept or decline", true
		item.ReadyIn, item.ReadyHint = suggestedReadyIn(row)
		if domain.PickupUnattended(row.PlacedAt, time.Now(), row.Stage, domain.UnattendedThreshold()) {
			item.Unattended = true
			item.Status = "Waiting too long: accept or decline"
		}
	case "accepted":
		item.Status, item.NextAction, item.NextLabel = "Accepted", "prepare", "Start preparing"
	case "preparing":
		item.Status, item.NextAction, item.NextLabel = "Preparing", "ready", "Mark ready"
	case "ready":
		item.Status, item.NextAction, item.NextLabel = "Ready", "collect", "Mark collected"
		if row.ReadyAt != nil {
			review := domain.ReviewNoShow(*row.ReadyAt, time.Now(), 0, false)
			item.CanNoShow = review.Due
			if !review.Due {
				item.NoShowFrom = date(&review.At)
			}
		}
	case "collected":
		item.Status = "Collected"
	case "cancelled":
		item.Status = "Cancelled"
	}
	switch row.Notice {
	case "sent":
		item.Notice = "Ready email sent."
	case "unconfirmed":
		item.Notice = "Ready email delivery unconfirmed. Contact the customer directly if needed."
	case "attempted":
		item.Notice = "Ready email already requested. Check with the customer if needed."
	case "queued":
		item.Notice = "Ready email queued. We'll keep trying."
	case "failed":
		item.Notice = "Ready email couldn't be delivered. Contact the customer directly, or resend it."
	default:
		if row.Stage == "ready" && !item.CanNotify {
			item.Notice = "Contact the customer directly to let them know."
		}
	}
	if row.FailedMail > 0 && row.Notice != "failed" {
		item.Notice = strings.TrimSpace(item.Notice + " An email to this customer couldn't be delivered.")
	}
	return item
}

// defaultReadyMinutes is what the accept form offers when no line of the
// order has a usual preparation time.
const defaultReadyMinutes = 20

// suggestedReadyIn is the minutes until ready that accepting an order
// offers: the longest usual preparation time among its lines (#1555), or
// defaultReadyMinutes when none has one. It is only a suggestion; the hint
// says where it came from.
func suggestedReadyIn(row repository.PickupWorkflow) (int, string) {
	if row.PrepMinutes < repository.PrepMinutesLowest || row.PrepMinutes > repository.PrepMinutesHighest {
		return defaultReadyMinutes, ""
	}
	return row.PrepMinutes, fmt.Sprintf("Suggested from %s, which usually takes %s. Change it if needed.",
		row.PrepItem, repository.PrepMinutesLabel(row.PrepMinutes))
}

// pickupTimeLabel says when the customer wants an order, in the store's
// time: the time they booked, or as soon as possible when they booked none.
func pickupTimeLabel(slot *domain.PickupSlot, loc *time.Location) string {
	if slot == nil {
		return "As soon as possible"
	}
	return repository.PickupSlotLabel(domain.PickupSlot{Start: slot.Start.In(loc), End: slot.End.In(loc)})
}

func (h *PickupQueueHandler) apply(w http.ResponseWriter, r *http.Request, account domain.Account) {
	workspaceID := account.Workspace.ID
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if err := r.ParseForm(); err != nil || len(r.PostForm["action"]) != 1 {
		http.Error(w, "Choose a pickup action.", http.StatusBadRequest)
		return
	}
	action := r.PostForm.Get("action")
	switch action {
	case "accept", "decline", "noshow", "prepare", "ready", "collect":
		h.transition(w, r, account, id, action)
		return
	case "paid":
		h.paidHandoff(w, r, account, id)
		return
	case "revoke_link":
		h.revokeLink(w, r, workspaceID, id)
		return
	case "notify", "resend":
		if h.mailer == nil {
			http.Error(w, "Pickup email is unavailable.", http.StatusServiceUnavailable)
			return
		}
	default:
		http.Error(w, "Choose a pickup action.", http.StatusBadRequest)
		return
	}
	if action == "resend" {
		h.resend(w, r, workspaceID, id)
		return
	}
	notice, err := h.repo.Apply(r.Context(), workspaceID, id, action)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, repository.ErrStatusChange):
		h.redirect(w, r, id, "changed")
		return
	case err != nil:
		log.Printf("pickup queue action: %v", err)
		http.Error(w, "The pickup could not be updated.", http.StatusServiceUnavailable)
		return
	}
	result := h.sendNotice(r.Context(), workspaceID, id, notice)
	h.redirect(w, r, id, result)
}

// transition applies one step of the pickup contract (#524): the page
// sends the version it showed and a stable event ID, so a stale page gets
// "changed" and a repeated submit gets the earlier result.
func (h *PickupQueueHandler) transition(w http.ResponseWriter, r *http.Request, account domain.Account, id int, action string) {
	// A missing version can't match, but the order is still looked up
	// first, so another business's ID answers 404 like any other.
	version, err := strconv.Atoi(r.PostForm.Get("version"))
	if err != nil || version < 0 {
		version = -1
	}
	estimate, _ := strconv.Atoi(r.PostForm.Get("estimate"))
	pa := repository.PickupAction{
		Action: action, Version: version, EventKey: r.PostForm.Get("event"),
		Reason: r.PostForm.Get("reason"), EstimateMinutes: estimate,
		AllowUnpaid: r.PostForm.Get("unpaid") == "1", Actor: account.User,
	}
	if action == "noshow" {
		// A missed pickup is a decline that waits for the grace period.
		pa.Action, pa.NoShow = "decline", true
	}
	if pa.Action == "decline" && r.PostForm.Get("reverse_payments") == "1" {
		pa.ReversePayments = true
		pa.BusinessDay = time.Now().In(config.BusinessLocation(r.Context(), h.loc))
	}
	if pa.Action == "collect" {
		// An uninvoiced order is invoiced as it is handed over: unpaid
		// (#1108), or free, so its cost reaches the books (#1663).
		pa.BusinessDay = time.Now().In(config.BusinessLocation(r.Context(), h.loc))
		pa.InvoiceDueDays = services.InvoiceTermsDays
	}
	res, err := h.repo.Transition(r.Context(), account.Workspace.ID, id, pa)
	switch {
	case err == nil && res.Replayed:
		h.redirect(w, r, id, "done")
	case err == nil:
		h.redirect(w, r, id, "")
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrStatusChange):
		h.redirect(w, r, id, "changed")
	case errors.Is(err, repository.ErrPickupKeyReused):
		h.redirect(w, r, id, "reused")
	case errors.Is(err, repository.ErrPickupUnpaid):
		h.redirect(w, r, id, "unpaid")
	case errors.Is(err, repository.ErrPickupReason):
		h.redirect(w, r, id, "reason")
	case errors.Is(err, repository.ErrPickupNoShowEarly):
		h.redirect(w, r, id, "graceopen")
	case errors.Is(err, repository.ErrDrawerClosed), errors.Is(err, repository.ErrPaymentPosted):
		h.redirect(w, r, id, "noreverse")
	case errors.Is(err, repository.ErrOrderInvoiced):
		h.redirect(w, r, id, "invoiced")
	case errors.Is(err, repository.ErrPeriodClosed):
		h.redirect(w, r, id, "booksclosed")
	default:
		log.Printf("pickup transition order=%d action=%s: %v", id, action, err)
		http.Error(w, "The pickup could not be updated.", http.StatusServiceUnavailable)
	}
}

// newPickupEventKey is a random ID for one submit of one action form.
func newPickupEventKey() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func (h *PickupQueueHandler) redirect(w http.ResponseWriter, r *http.Request, id int, notice string) {
	path := PickupQueuePath
	if notice != "" {
		path += "?notice=" + notice
	}
	http.Redirect(w, r, fmt.Sprintf("%s#pickup-%d", path, id), http.StatusSeeOther)
}

func (h *PickupQueueHandler) sendNotice(ctx context.Context, workspaceID, id int, _ repository.PickupNotice) string {
	// Apply queued the email with the reservation (#529); send it now.
	out, ok := pickupmail.DeliverNow(ctx, h.repo.MailDB(), h.mailer, h.baseURL, workspaceID, id, repository.PickupEventReady, "")
	result := "unconfirmed"
	switch {
	case ok && out.Status == repository.PickupMailAccepted:
		result = "sent"
	case ok && out.Status == repository.PickupMailPending:
		return "queued" // the sender retries; the queue shows the outcome
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pickupMailTimeout)
	defer cancel()
	if err := h.repo.FinishNotice(saveCtx, workspaceID, id, result); err != nil {
		log.Printf("pickup order %d: could not record ready email outcome: %v", id, err)
	}
	return result
}

// revokeLink stops the customer's private status link (#526). The answer
// is the same whether or not the order had a working link.
func (h *PickupQueueHandler) revokeLink(w http.ResponseWriter, r *http.Request, workspaceID, id int) {
	stopped, err := h.repo.RevokeStatusLink(r.Context(), workspaceID, id, time.Now())
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		log.Printf("pickup status link revoke for order %d: %v", id, err)
		http.Error(w, "The link could not be revoked.", http.StatusServiceUnavailable)
		return
	}
	if !stopped {
		h.redirect(w, r, id, "nolink")
		return
	}
	userID := 0
	if acct, ok := AccountFrom(r.Context()); ok {
		userID = acct.User.ID
	}
	log.Printf("pickup order %d: status link revoked by user %d", id, userID)
	h.redirect(w, r, id, "revoked")
}

// resend requeues an order's failed customer emails and tries them now.
// The request records who asked.
func (h *PickupQueueHandler) resend(w http.ResponseWriter, r *http.Request, workspaceID, id int) {
	userID := 0
	if acct, ok := AccountFrom(r.Context()); ok {
		userID = acct.User.ID
	}
	n, err := h.repo.ResendPickupMail(r.Context(), workspaceID, id, userID)
	if err != nil {
		log.Printf("pickup queue resend: %v", err)
		http.Error(w, "The email could not be resent.", http.StatusServiceUnavailable)
		return
	}
	if n == 0 {
		h.redirect(w, r, id, "changed")
		return
	}
	result := "resent"
	for _, event := range []string{repository.PickupEventReceived, repository.PickupEventReady, repository.PickupEventCollectReminder, repository.PickupEventCancelled, repository.PickupEventCollected} {
		out, ok := pickupmail.DeliverNow(r.Context(), h.repo.MailDB(), h.mailer, h.baseURL, workspaceID, id, event, "")
		if !ok {
			continue
		}
		switch out.Status {
		case repository.PickupMailPending:
			if result == "resent" {
				result = "queued"
			}
		case repository.PickupMailFailed:
			result = "failed"
		}
	}
	log.Printf("pickup order %d: %d failed email(s) resent by user %d", id, n, userID)
	h.redirect(w, r, id, result)
}

// paidHandoff takes the balance the page showed at the counter and hands
// the order over in one submit (#1262). Everything happens in the collect
// transaction (repository.PickupPayment): the stage, version, event key and
// balance are checked under lock before anything is written, and any
// refusal writes nothing. The form's event ID is the payment's request key
// and the handoff's event key, so a repeated submit records one of each.
func (h *PickupQueueHandler) paidHandoff(w http.ResponseWriter, r *http.Request, account domain.Account, id int) {
	version, err := strconv.Atoi(r.PostForm.Get("version"))
	if err != nil || version < 0 {
		version = -1
	}
	method := r.PostForm.Get("method")
	expected, err := strconv.ParseInt(r.PostForm.Get("due"), 10, 64)
	if err != nil || expected <= 0 {
		expected = -1
	}
	day := time.Now().In(config.BusinessLocation(r.Context(), h.loc))
	res, err := h.repo.Transition(r.Context(), account.Workspace.ID, id, repository.PickupAction{
		Action: "collect", Version: version, EventKey: r.PostForm.Get("event"), Actor: account.User,
		Payment: &repository.PickupPayment{ExpectedCents: expected, Method: method, Day: day, DueDays: services.InvoiceTermsDays},
	})
	switch {
	case err == nil && res.Replayed:
		h.redirect(w, r, id, "done")
	case err == nil:
		h.redirect(w, r, id, "paid")
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrPickupReason):
		h.redirect(w, r, id, "method")
	case errors.Is(err, repository.ErrStatusChange):
		h.redirect(w, r, id, "changed")
	case errors.Is(err, repository.ErrPickupKeyReused):
		h.redirect(w, r, id, "reused")
	case errors.Is(err, repository.ErrPickupBalanceChanged):
		h.redirect(w, r, id, "balance")
	case errors.Is(err, repository.ErrDrawerClosed):
		h.redirect(w, r, id, "drawerclosed")
	default:
		log.Printf("pickup paid handoff order=%d: %v", id, err)
		http.Error(w, "The pickup could not be updated.", http.StatusServiceUnavailable)
	}
}
