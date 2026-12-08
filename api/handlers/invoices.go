package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// InvoicesHandler serves the invoices page (/invoices), creating an
// invoice from an order (POST /invoices) and status changes
// (POST /invoices/{id}/status), and the invoice PDF (GET /invoices/{id}.pdf).
type InvoicesHandler struct {
	Renderer *render.Renderer
	Invoices *services.InvoiceService // nil when no database is configured
}

func NewInvoicesHandler(r *render.Renderer, svc *services.InvoiceService) *InvoicesHandler {
	return &InvoicesHandler{Renderer: r, Invoices: svc}
}

func (h *InvoicesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/invoices" && r.Method == http.MethodGet:
		h.list(w, r)
	case r.URL.Path == "/invoices" && r.Method == http.MethodPost:
		h.create(w, r)
	case strings.HasPrefix(r.URL.Path, "/invoices/") && strings.HasSuffix(r.URL.Path, ".pdf") &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.pdf(w, r)
	case strings.HasPrefix(r.URL.Path, "/invoices/") && strings.HasSuffix(r.URL.Path, "/status") && r.Method == http.MethodPost:
		h.setStatus(w, r)
	case r.URL.Path == "/invoices" || strings.HasSuffix(r.URL.Path, "/status"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (h *InvoicesHandler) list(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "Invoices", Description: "Bills for customer orders", Page: "invoices"}
	view := &data.Invoices
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		view.Business = acct.Workspace.Name
	}

	if h.Invoices == nil {
		view.Unavailable = true
	} else if invoices, err := h.Invoices.ListInvoices(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ ListInvoices error:", err)
		view.Unavailable = true
	} else {
		today := h.Invoices.Today()
		for _, inv := range invoices {
			row := invoiceRow(inv, today)
			view.Rows = append(view.Rows, row)
			switch row.Status {
			case "overdue":
				view.Overdue += inv.Amount
				view.Outstanding += inv.Amount
				view.OverdueCount++
				view.Unpaid++
			case domain.InvoiceStatusUnpaid:
				view.Outstanding += inv.Amount
				view.Unpaid++
			case domain.InvoiceStatusPaid:
				view.Paid++
			case domain.InvoiceStatusVoid:
				view.Void++
			}
		}
	}

	q := r.URL.Query()
	if id, err := strconv.Atoi(q.Get("id")); err == nil {
		for i, row := range view.Rows {
			if row.ID == id {
				view.SelectedID = id
				view.Rows[i].Selected = true
				switch q.Get("done") {
				case "created":
					view.Notice = row.Code + " was issued for " + row.OrderCode + "."
				case domain.InvoiceStatusPaid:
					view.Notice = row.Code + " was marked paid."
				case domain.InvoiceStatusVoid:
					view.Notice = row.Code + " was voided."
				}
			}
		}
	}
	if q.Get("error") == "status" {
		view.Error = "Only unpaid invoices can be marked paid or voided."
	}
	// No invoice opens unless asked for (see the orders list).

	h.Renderer.OK(w, "invoices", data)
}

func (h *InvoicesHandler) create(w http.ResponseWriter, r *http.Request) {
	if h.Invoices == nil {
		http.Error(w, "Invoices are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	orderID, err := strconv.Atoi(r.PostFormValue("order"))
	if err != nil || orderID <= 0 {
		http.Error(w, "Choose an order to invoice.", http.StatusBadRequest)
		return
	}

	inv, err := h.Invoices.CreateInvoice(r.Context(), workspaceID(r), orderID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrInvoiceCancelledOrder):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=cancelled", orderID), http.StatusSeeOther)
	case errors.Is(err, services.ErrAlreadyInvoiced):
		// Someone else just invoiced it: show the order, which links to it.
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d", orderID), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ CreateInvoice error:", err)
		http.Error(w, "The invoice could not be created. Please try again.", http.StatusInternalServerError)
	default:
		log.Printf("✅ Invoice created: id=%d %s", inv.ID, inv.Code())
		http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&done=created", inv.ID), http.StatusSeeOther)
	}
}

// pdf serves /invoices/{id}.pdf: the invoice to print or send. ?view=1
// opens it in the browser instead of downloading.
func (h *InvoicesHandler) pdf(w http.ResponseWriter, r *http.Request) {
	if h.Invoices == nil {
		http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/invoices/"), ".pdf"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	business := ""
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		business = acct.Workspace.Name
	}
	doc, err := h.Invoices.InvoicePDF(r.Context(), workspaceID(r), id, business)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ invoice PDF error:", err)
		http.Error(w, "The invoice PDF could not be made. Please try again.", http.StatusInternalServerError)
		return
	}
	disposition := "attachment"
	if r.URL.Query().Get("view") == "1" {
		disposition = "inline"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/pdf")
	hdr.Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disposition, doc.FileName))
	hdr.Set("Content-Length", strconv.Itoa(len(doc.PDF)))
	hdr.Set("Cache-Control", "private, no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		return
	}
	w.Write(doc.PDF)
}

func (h *InvoicesHandler) setStatus(w http.ResponseWriter, r *http.Request) {
	if h.Invoices == nil {
		http.Error(w, "Invoices are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/invoices/"), "/status"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	status := r.PostFormValue("status")

	err = h.Invoices.SetInvoiceStatus(r.Context(), workspaceID(r), id, status)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrInvoiceStatus):
		http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&error=status", id), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ SetInvoiceStatus error:", err)
		http.Error(w, "The invoice could not be updated. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&done=%s", id, status), http.StatusSeeOther)
	}
}

func invoiceRow(inv domain.Invoice, today time.Time) render.InvoiceRow {
	const day = "Jan 2, 2006"
	c := inv.Customer
	row := render.InvoiceRow{
		ID:        inv.ID,
		Code:      inv.Code(),
		OrderID:   inv.OrderID,
		OrderCode: inv.Order.Code(),
		Customer:  services.CustomerName(c),
		IssueDate: inv.IssueDate.Format(day),
		DueDate:   inv.DueDate.Format(day),
		Amount:    inv.Amount,
		Status:    inv.Status,
		Open:      inv.Status == domain.InvoiceStatusUnpaid,
		Notes:     inv.Order.Notes,
	}
	if inv.Overdue(today) {
		row.Status = "overdue"
	}
	row.StatusLabel = invoiceStatusLabel(row.Status)
	if !inv.PaidOn.IsZero() {
		row.PaidOn = inv.PaidOn.Format(day)
	}

	cr := customerRow(c)
	for _, line := range append([]string{c.Company}, strings.Split(cr.Address, "\n")...) {
		if line != "" && line != row.Customer {
			row.BillTo = append(row.BillTo, line)
		}
	}
	for _, line := range []string{c.Email, c.PhoneNumber} {
		if line != "" {
			row.BillTo = append(row.BillTo, line)
		}
	}

	for _, it := range inv.Order.Items {
		row.Items = append(row.Items, render.OrderItemRow{
			SKU: it.SKU, Name: it.Name, Quantity: it.Quantity, UnitPrice: it.UnitPrice, LineTotal: it.LineTotal,
		})
	}
	return row
}

// invoiceStatusLabel writes an invoice status for people: "Overdue".
func invoiceStatusLabel(s string) string {
	switch s {
	case domain.InvoiceStatusUnpaid:
		return "Unpaid"
	case "overdue":
		return "Overdue"
	case domain.InvoiceStatusPaid:
		return "Paid"
	case domain.InvoiceStatusVoid:
		return "Void"
	}
	return s
}
