package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

const PickupQueuePath = "/orders/pickups"

type PickupQueueHandler struct {
	renderer *render.Renderer
	repo     *repository.PickupWorkflowRepository
	mailer   mail.Mailer
	loc      *time.Location
}

func NewPickupQueueHandler(renderer *render.Renderer, repo *repository.PickupWorkflowRepository, mailer mail.Mailer, loc *time.Location) *PickupQueueHandler {
	return &PickupQueueHandler{renderer: renderer, repo: repo, mailer: mailer, loc: loc}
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
	default:
		if row.Stage == "ready" && !item.CanNotify {
			item.Notice = "Contact the customer directly to let them know."
		}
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
	case "notify":
		if h.mailer == nil {
			http.Error(w, "Pickup email is unavailable.", http.StatusServiceUnavailable)
			return
		}
	default:
		http.Error(w, "Choose a pickup action.", http.StatusBadRequest)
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

func (h *PickupQueueHandler) sendNotice(ctx context.Context, workspaceID, id int, notice repository.PickupNotice) string {
	ctx = context.WithoutCancel(ctx)
	sendCtx, cancel := context.WithTimeout(ctx, pickupMailTimeout)
	defer cancel()
	code := domain.Order{Number: notice.Number}.Code()
	body := fmt.Sprintf("Your order %s is ready to collect from %s. Bring your order number when you pick up.", code, notice.Store)
	if notice.Address != "" {
		body += "\nPickup address: " + notice.Address
	}
	if notice.Instructions != "" {
		body += "\nArrival instructions: " + notice.Instructions
	}
	result := "sent"
	if err := h.mailer.Send(sendCtx, mail.Message{
		To:       notice.To,
		ReplyTo:  notice.ReplyTo,
		FromName: notice.Store + " via AumKeeper",
		Subject:  "Pickup ready: " + code,
		Body:     body,
	}); err != nil {
		log.Printf("pickup order %d: ready email delivery unconfirmed", id)
		result = "unconfirmed"
	}
	saveCtx, saveCancel := context.WithTimeout(ctx, pickupMailTimeout)
	defer saveCancel()
	if err := h.repo.FinishNotice(saveCtx, workspaceID, id, result); err != nil {
		log.Printf("pickup order %d: could not record ready email outcome: %v", id, err)
	}
	return result
}
