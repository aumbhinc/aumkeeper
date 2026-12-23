package handlers

import (
	"aumkeeper/internal/currency"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// CustomerMergeHandler lets owners and admins review possible duplicate
// customers and merge one into another (#437). Nothing is merged
// automatically: every merge starts from a preview and needs a confirm.
type CustomerMergeHandler struct {
	renderer *render.Renderer
	pool     *pgxpool.Pool
}

func NewCustomerMergeHandler(renderer *render.Renderer, pool *pgxpool.Pool) *CustomerMergeHandler {
	return &CustomerMergeHandler{renderer: renderer, pool: pool}
}

var duplicateReasonText = map[string]string{
	repository.DuplicatePhone:   "same phone number",
	repository.DuplicateName:    "same name",
	repository.DuplicateCompany: "same company",
	repository.DuplicateEmail:   "online order used this email",
}

func (h *CustomerMergeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() || acct.Workspace == nil {
		http.Error(w, "Only owners and admins can merge customers.", http.StatusForbidden)
		return
	}
	if h.pool == nil {
		http.Error(w, "Customer merging is unavailable.", http.StatusServiceUnavailable)
		return
	}
	ws := acct.Workspace.ID
	switch {
	case r.URL.Path == "/customers/duplicates" && r.Method == http.MethodGet:
		h.duplicates(w, r, ws)
	case r.URL.Path == "/customers/merge" && r.Method == http.MethodGet:
		h.preview(w, r, ws, http.StatusOK, "")
	case r.URL.Path == "/customers/merge" && r.Method == http.MethodPost:
		h.merge(w, r, ws, acct.User.ID)
	default:
		http.NotFound(w, r)
	}
}

func card(c repository.MergeCustomer, money currency.Currency) render.MergeCustomerCard {
	return render.MergeCustomerCard{
		ID: c.ID, Name: c.Name, Email: c.Email, Phone: c.Phone, Address: c.Address,
		Status: c.Status, PriceLevel: c.PriceLevel, Since: c.CreatedAt.Format("Jan 2, 2006"),
		Sales: money.Cents(c.OrderTotalCents), Balance: money.Cents(c.BalanceCents),
		Orders: c.Orders, OpenOrders: c.OpenOrders, Invoices: c.Invoices, Documents: c.Documents + c.DocRequests,
		HasPhoto: c.HasPhoto,
	}
}

func (h *CustomerMergeHandler) page(r *http.Request, title string) *render.RenderData {
	return &render.RenderData{Title: title, Page: "customers", Account: accountFor(r)}
}

func (h *CustomerMergeHandler) duplicates(w http.ResponseWriter, r *http.Request, ws int) {
	data := h.page(r, "Possible duplicate customers")
	switch r.URL.Query().Get("notice") {
	case "merged":
		data.CustomerMerge.Notice = "Customers merged."
	case "already":
		data.CustomerMerge.Notice = "Those customers were already merged."
	}
	pairs, err := repository.FindDuplicateCustomers(r.Context(), h.pool, ws, 50)
	if err != nil {
		log.Printf("duplicate customers for workspace %d: %v", ws, err)
		data.CustomerMerge.Error = "Possible duplicates could not be loaded. Please try again."
		h.renderer.RenderStatus(w, http.StatusServiceUnavailable, "customer_duplicates", data)
		return
	}
	for _, p := range pairs {
		reasons := make([]string, 0, len(p.Reasons))
		for _, reason := range p.Reasons {
			if text, ok := duplicateReasonText[reason]; ok {
				reasons = append(reasons, text)
			}
		}
		data.CustomerMerge.Pairs = append(data.CustomerMerge.Pairs, render.DuplicatePairRow{
			A: card(p.A, businessCurrency(r)), B: card(p.B, businessCurrency(r)), Reasons: strings.Join(reasons, ", "),
		})
	}
	h.renderer.OK(w, "customer_duplicates", data)
}

func mergeIDs(values url.Values) (keep, drop int, ok bool) {
	keep, err1 := strconv.Atoi(values.Get("keep"))
	drop, err2 := strconv.Atoi(values.Get("drop"))
	return keep, drop, err1 == nil && err2 == nil && keep > 0 && drop > 0
}

func (h *CustomerMergeHandler) preview(w http.ResponseWriter, r *http.Request, ws, status int, problem string) {
	values := r.URL.Query()
	if r.Method == http.MethodPost {
		values = r.PostForm
	}
	keep, drop, ok := mergeIDs(values)
	if !ok {
		http.NotFound(w, r)
		return
	}
	p, err := repository.PreviewCustomerMerge(r.Context(), h.pool, ws, keep, drop)
	switch {
	case errors.Is(err, repository.ErrNotFound), errors.Is(err, repository.ErrMergeBlocked):
		// Unknown, the same record twice, or another workspace's customer.
		http.NotFound(w, r)
		return
	case err != nil:
		log.Printf("customer merge preview: %v", err)
		http.Error(w, "The merge could not be prepared.", http.StatusServiceUnavailable)
		return
	}
	data := h.page(r, "Merge customers")
	view := &data.CustomerMerge
	view.Keep, view.Drop = card(p.Keep, businessCurrency(r)), card(p.Drop, businessCurrency(r))
	view.Blockers, view.Notes, view.Version = p.Blockers, p.Notes, p.Version
	view.CanMerge = len(p.Blockers) == 0
	view.Error = problem
	view.SwapLink = fmt.Sprintf("/customers/merge?keep=%d&drop=%d", drop, keep)
	h.renderer.RenderStatus(w, status, "customer_merge", data)
}

func (h *CustomerMergeHandler) merge(w http.ResponseWriter, r *http.Request, ws, userID int) {
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	keep, drop, ok := mergeIDs(r.PostForm)
	if !ok || r.PostForm.Get("confirm") != "yes" {
		http.Error(w, "Confirm the merge.", http.StatusBadRequest)
		return
	}
	res, err := repository.MergeCustomers(r.Context(), h.pool, ws, keep, drop, userID, r.PostForm.Get("version"))
	switch {
	case err == nil && res.AlreadyMerged:
		http.Redirect(w, r, "/customers/duplicates?notice=already", http.StatusSeeOther)
	case err == nil:
		log.Printf("customer %d merged into %d in workspace %d by user %d: %d orders, %d documents moved",
			drop, keep, ws, userID, res.OrdersMoved, res.DocsMoved)
		http.Redirect(w, r, "/customers/duplicates?notice=merged", http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrMergeChanged):
		h.preview(w, r, ws, http.StatusConflict, "One of these customers changed since you opened this page. Review the details again, then merge.")
	case errors.Is(err, repository.ErrMergeBlocked):
		h.preview(w, r, ws, http.StatusConflict, "These customers can't be merged until the problems below are fixed.")
	default:
		log.Printf("customer merge %d into %d: %v", drop, keep, err)
		h.preview(w, r, ws, http.StatusInternalServerError, "The merge didn't happen, and nothing was changed. Please try again.")
	}
}
