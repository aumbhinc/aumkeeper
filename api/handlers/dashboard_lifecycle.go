package handlers

import (
	"log"
	"net/http"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// DashboardLifecyclePath saves an owner's stage preference.
const DashboardLifecyclePath = "/dashboard/lifecycle"

const businessPlanURL = "/tools/business-plan-generator"

// Include a stage only when AumKeeper has a tool for its next action.
var lifecycleStages = []render.LifecycleStage{
	{Key: "idea", Label: "Idea", Action: "Explore your idea", Href: businessPlanURL},
	{Key: "research", Label: "Market research", Action: "Identify your first customers", Href: businessPlanURL},
	{Key: "validation", Label: "Customer validation", Action: "Plan a customer demand check", Href: businessPlanURL},
	{Key: "model", Label: "Business model", Action: "Estimate your costs and sales", Href: businessPlanURL},
	{Key: "plan", Label: "Business plan", Action: "Review your planning assumptions", Href: businessPlanURL},
	{Key: "launch", Label: "Launch", Action: "Add your first product", Href: "/addproduct?next=order"},
	{Key: "selling", Label: "Selling", Action: "Make your first sale", Href: "/addorder"},
	{Key: "operations", Label: "Daily operations", Action: "Review your daily checklists", Href: "/checklists"},
	{Key: "review", Label: "Business review", Action: "Review your sales and collections", Href: "/executive"},
	{Key: "growth", Label: "Growth", Action: "Review your online store", Href: "/online-store"},
}

func lifecycleStage(key string) (render.LifecycleStage, bool) {
	for _, stage := range lifecycleStages {
		if stage.Key == key {
			return stage, true
		}
	}
	return render.LifecycleStage{}, false
}

func dashboardLifecycle(c repository.DashboardCounts) render.DashboardLifecycle {
	key := "idea"
	switch {
	case c.HasSale && c.HasPublishedStore:
		key = "growth"
	case c.HasSale && c.HasShifts:
		key = "review"
	case c.HasSale:
		key = "operations"
	case c.Products > 0 || c.Orders > 0:
		key = "selling"
	case c.HasStartupPlan:
		key = "launch"
	}

	automatic, _ := lifecycleStage(key)
	stage, manual := lifecycleStage(c.LifecycleStage)
	if !manual {
		stage = automatic
	}
	if stage.Key == "selling" && c.Orders > 0 {
		stage.Action, stage.Href = "Review your orders", "/orders"
	}
	return render.DashboardLifecycle{Stage: stage, Options: lifecycleStages, Manual: manual, Planning: manual && stage.Href == businessPlanURL}
}

func (h *DashboardHandler) saveLifecycle(w http.ResponseWriter, r *http.Request) {
	acct, signedIn := AccountFrom(r.Context())
	if !signedIn || acct.Role != domain.RoleOwner || acct.Workspace == nil {
		http.Error(w, "Only the workspace owner can change the business stage.", http.StatusForbidden)
		return
	}
	if h.Service == nil {
		http.Error(w, "The dashboard is temporarily unavailable.", http.StatusServiceUnavailable)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil || len(r.PostForm["stage"]) != 1 {
		http.Error(w, "Choose a business stage from the list.", http.StatusBadRequest)
		return
	}
	key := r.PostForm.Get("stage")
	if _, ok := lifecycleStage(key); key != "" && !ok {
		http.Error(w, "Choose a business stage from the list.", http.StatusBadRequest)
		return
	}
	if err := h.Service.SetLifecycleStage(r.Context(), acct.Workspace.ID, acct.User.ID, key); err != nil {
		log.Println("dashboard lifecycle:", err)
		http.Error(w, "Could not save the business stage.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/dashboard#business-stage", http.StatusSeeOther)
}
