package handlers

import (
	"aumkeeper/internal/currency"
	"fmt"
	"log"
	"net/http"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// PickupReviewPath is the read-only page of online pickup orders whose
// stock, payment and stage records disagree (#527).
const PickupReviewPath = "/orders/pickups/review"

// PickupReviewHandler shows those orders to owners and admins. It reads
// only: it never marks an order paid, moves stock or posts to the books.
type PickupReviewHandler struct {
	renderer *render.Renderer
	repo     *repository.PickupWorkflowRepository
	loc      *time.Location
}

func NewPickupReviewHandler(renderer *render.Renderer, repo *repository.PickupWorkflowRepository, loc *time.Location) *PickupReviewHandler {
	return &PickupReviewHandler{renderer: renderer, repo: repo, loc: loc}
}

func (h *PickupReviewHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	account, ok := AccountFrom(r.Context())
	if !ok || !account.CanManageTeam() || account.Workspace == nil {
		http.Error(w, "Only owners and admins can review pickup orders.", http.StatusForbidden)
		return
	}
	if h.repo == nil {
		http.Error(w, "The pickup review is unavailable.", http.StatusServiceUnavailable)
		return
	}
	data := &render.RenderData{Title: "Pickup order check", Page: "orders", Account: accountFor(r)}
	view := &data.PickupReview
	view.Days = int(repository.PickupDiscrepancyWindow / (24 * time.Hour))
	found, truncated, err := h.repo.PickupDiscrepancies(r.Context(), account.Workspace.ID, time.Now(), repository.DefaultDiscrepancyLimit)
	if err != nil {
		log.Printf("pickup review load: %v", err)
		view.Error = "The check could not run. Please try again."
		h.renderer.RenderStatus(w, http.StatusServiceUnavailable, "pickup_review", data)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.loc)
	view.Truncated = truncated
	for _, d := range found {
		problem, next := describePickupDiscrepancy(d, businessCurrency(r))
		view.Rows = append(view.Rows, render.PickupReviewRow{
			OrderID: d.OrderID, InvoiceID: d.InvoiceID, Code: domain.Order{Number: d.Number}.Code(),
			Placed: d.PlacedAt.In(loc).Format("Jan 2, 3:04 PM MST"), Problem: problem, Next: next,
		})
	}
	h.renderer.OK(w, "pickup_review", data)
}

// describePickupDiscrepancy says in plain words what disagrees and what a
// person should look at. It never suggests an automatic fix.
func describePickupDiscrepancy(d repository.PickupDiscrepancy, money currency.Currency) (problem, next string) {
	item := d.Detail
	if item == "" {
		item = "an item"
	}
	switch d.Kind {
	case repository.DiscrepancyStockNotTaken:
		return fmt.Sprintf("No stock was taken for %s.", item), "Check the product's stock history, and count the shelf if it looks wrong."
	case repository.DiscrepancyStockNotReturned:
		return fmt.Sprintf("This order is cancelled but the stock for %s did not all come back.", item), "Check the product's stock history, and count the shelf."
	case repository.DiscrepancyStockReturnedTwice:
		return fmt.Sprintf("This order is cancelled and the stock for %s came back more than once.", item), "Check the product's stock history, and count the shelf."
	case repository.DiscrepancyNoPaymentRecord:
		return fmt.Sprintf("Handed over with no invoice, payment or unpaid-handoff record (order total %s).", money.Format(d.Amount)), "Find out if the customer paid. Record it from the order, or note it as unpaid."
	case repository.DiscrepancyUnpaidNotInvoiced:
		problem = fmt.Sprintf("Handed over unpaid (%s owed) with no invoice, so the sale and the amount owed are not in your books.", money.Format(d.Amount))
		if d.Detail == "void" {
			return problem, "Its invoice was voided before the handoff and an order can't have a second one. Ask your bookkeeper how to record it."
		}
		return problem, "Open the order and create its invoice."
	case repository.DiscrepancyFreeNotInvoiced:
		problem = "Given away free and handed over with no invoice, so what the goods cost is still counted as stock in your books."
		if d.Detail == "void" {
			return problem, "Its invoice was voided before the handoff and an order can't have a second one. Ask your bookkeeper how to record it."
		}
		return problem, fmt.Sprintf("Open the order and create its invoice. At %s it records only what the goods cost.", money.Format(0))
	case repository.DiscrepancyBalanceAfterHandoff:
		return fmt.Sprintf("Handed over, but the invoice still shows %s owed and no unpaid handoff was recorded.", money.Format(d.Amount)), "Open the invoice and record the payment if it was received."
	case repository.DiscrepancyPaidButCancelled:
		return fmt.Sprintf("This order is cancelled but its invoice has %s paid against it.", money.Format(d.Amount)), "Decide whether the customer needs a refund, then fix the invoice."
	case repository.DiscrepancyStageMismatch:
		return fmt.Sprintf("The order's status and its pickup stage (%s) disagree.", d.Detail), "Open the order and check what happened to it."
	}
	return "These records disagree.", "Open the order and check."
}
