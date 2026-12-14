package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupmail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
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
		h.apply(w, r, account.Workspace.ID)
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
		view.Error = "That action is no longer available. Review the order’s current status."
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
		item := pickupQueueRow(row, loc, h.mailer != nil)
		if row.Stage == "collected" || row.Stage == "cancelled" {
			view.Recent = append(view.Recent, item)
		} else {
			view.Active = append(view.Active, item)
		}
	}
	h.renderer.OK(w, "pickup_queue", data)
}

func pickupQueueRow(row repository.PickupWorkflow, loc *time.Location, mailEnabled bool) render.PickupQueueRow {
	date := func(value *time.Time) string {
		if value == nil {
			return ""
		}
		return value.In(loc).Format("Jan 2, 3:04 PM MST")
	}
	item := render.PickupQueueRow{
		ID: row.OrderID, InvoiceID: row.InvoiceID, TaskID: row.TaskID, Code: domain.Order{Number: row.Number}.Code(),
		Customer: row.Customer, Stage: row.Stage, Details: row.Details, CheckoutEmail: row.CheckoutEmail, Due: render.USD(row.Due), Outstanding: row.Due > 0,
		PreparingAt: date(row.PreparingAt), ReadyAt: date(row.ReadyAt), CollectedAt: date(row.CollectedAt),
		CanNotify: row.Stage == "ready" && row.CanNotify && mailEnabled,
		CanResend: row.FailedMail > 0 && mailEnabled,
	}
	switch row.Stage {
	case "new":
		item.Status, item.NextAction, item.NextLabel = "New", "prepare", "Start preparing"
	case "preparing":
		item.Status, item.NextAction, item.NextLabel = "Preparing", "ready", "Mark ready"
	case "ready":
		item.Status, item.NextAction, item.NextLabel = "Ready", "collect", "Mark collected"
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

func (h *PickupQueueHandler) apply(w http.ResponseWriter, r *http.Request, workspaceID int) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil || len(r.PostForm["action"]) != 1 {
		http.Error(w, "Choose a pickup action.", http.StatusBadRequest)
		return
	}
	action := r.PostForm.Get("action")
	switch action {
	case "prepare", "ready", "collect":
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
	if action == "notify" {
		result := h.sendNotice(r.Context(), workspaceID, id, notice)
		h.redirect(w, r, id, result)
		return
	}
	h.redirect(w, r, id, "")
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
	for _, event := range []string{repository.PickupEventReceived, repository.PickupEventReady, repository.PickupEventCancelled, repository.PickupEventCollected} {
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
