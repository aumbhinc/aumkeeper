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
	case strings.HasPrefix(r.URL.Path, "/invoices/") && strings.Contains(r.URL.Path, "/payments") && r.Method == http.MethodPost:
		h.payments(w, r)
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
				view.Overdue += inv.Balance()
				view.Outstanding += inv.Balance()
				view.OverdueCount++
				view.Unpaid++
			case domain.InvoiceStatusUnpaid, "partial":
				view.Outstanding += inv.Balance()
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
				case "payment":
					if row.Status == domain.InvoiceStatusPaid {
						view.Notice = "Payment recorded. " + row.Code + " is paid in full."
					} else {
						view.Notice = fmt.Sprintf("Payment recorded. %s still due on %s.", render.USD(row.Balance), row.Code)
					}
				case "payment_removed":
					view.Notice = "Payment removed from " + row.Code + "."
				}
			}
		}
	}
	if msg, ok := invoiceErrors[q.Get("error")]; ok {
		view.Error = msg
	}
	for _, m := range domain.PaymentMethods {
		view.Methods = append(view.Methods, render.PaymentMethodOption{Key: m.Key, Label: m.Label, RefLabel: m.RefLabel})
	}
	if h.Invoices != nil {
		view.Today = h.Invoices.Today().Format("2006-01-02")
	}
	// No invoice opens unless asked for (see the orders list).

	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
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
	case errors.Is(err, services.ErrInvoiceHasPayments):
		http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&error=has_payments", id), http.StatusSeeOther)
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
	row.AmountPaid, row.Balance, row.PartlyPaid = inv.AmountPaid, inv.Balance(), inv.PartlyPaid()
	row.Voidable = row.Open && inv.AmountPaid == 0
	if row.PartlyPaid && row.Status == domain.InvoiceStatusUnpaid {
		row.Status, row.StatusLabel = "partial", "Partly paid"
	}
	for _, p := range inv.Payments {
		row.Payments = append(row.Payments, render.InvoicePaymentRow{
			ID: p.ID, Date: p.PaidOn.Format(day), Amount: p.Amount, Method: domain.PaymentMethodLabel(p.Method),
			Reference: p.Reference, Note: p.Note, By: p.RecordedBy,
		})
	}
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
			SKU: it.SKU, Name: it.Name, Quantity: it.Quantity, UnitPrice: it.UnitPrice, Discount: it.Discount, LineTotal: it.LineTotal, Note: it.PriceNote,
		})
	}
	o := inv.Order
	row.Subtotal, row.ItemDiscounts, row.Discount, row.TaxRate, row.Tax = o.Subtotal, o.ItemDiscounts(), o.Discount, o.TaxRate, o.Tax
	row.Breakdown = row.ItemDiscounts > 0 || row.Discount > 0 || row.Tax > 0
	return row
}

// invoiceErrors are messages for ?error= on the invoices page.
var invoiceErrors = map[string]string{
	"status":       "Only unpaid invoices can be marked paid or voided.",
	"has_payments": "This invoice has payments. Remove them before voiding it.",
	"closed":       "This invoice is already paid or void.",
	"amount":       "Enter the amount received, up to the balance due.",
	"overpaid":     "That's more than the balance due. Enter the balance or less.",
	"paid_on":      "Enter the day the money was received (not in the future).",
	"method":       "Choose how they paid.",
	"reference":    "Keep the reference under 100 characters.",
	"note":         "Keep the note under 500 characters.",
	"no_payment":   "That payment was already removed.",
}

// payments handles POST /invoices/{id}/payments (record a payment) and
// POST /invoices/{id}/payments/{paymentID}/delete (remove one).
func (h *InvoicesHandler) payments(w http.ResponseWriter, r *http.Request) {
	if h.Invoices == nil {
		http.Error(w, "Invoices are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/invoices/"), "/"), "/")
	id, err := strconv.Atoi(parts[0])
	if err != nil || id <= 0 || len(parts) < 2 || parts[1] != "payments" {
		http.NotFound(w, r)
		return
	}
	back := func(q string) { http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&%s", id, q), http.StatusSeeOther) }

	if len(parts) == 4 && parts[3] == "delete" {
		pid, err := strconv.Atoi(parts[2])
		if err != nil || pid <= 0 {
			http.NotFound(w, r)
			return
		}
		err = h.Invoices.RemovePayment(r.Context(), workspaceID(r), id, pid)
		switch {
		case errors.Is(err, services.ErrPaymentNotFound):
			back("error=no_payment")
		case errors.Is(err, services.ErrInvoiceClosed):
			back("error=closed")
		case err != nil:
			log.Println("❌ RemovePayment error:", err)
			http.Error(w, "The payment could not be removed. Please try again.", http.StatusInternalServerError)
		default:
			back("done=payment_removed")
		}
		return
	}
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}

	in := services.PaymentInput{
		Amount: services.ParseAmount(r.PostFormValue("amount")), Method: r.PostFormValue("method"),
		Reference: r.PostFormValue("reference"), Note: r.PostFormValue("note"),
	}
	if d := strings.TrimSpace(r.PostFormValue("paid_on")); d != "" {
		t, err := time.Parse("2006-01-02", d)
		if err != nil {
			back("error=paid_on")
			return
		}
		in.PaidOn = t
	}
	var user domain.User
	if acct, ok := AccountFrom(r.Context()); ok {
		user = acct.User
	}
	_, err = h.Invoices.RecordPayment(r.Context(), workspaceID(r), id, user, in)
	var pe services.PaymentErrors
	switch {
	case errors.As(err, &pe):
		for _, k := range []string{"amount", "paid_on", "method", "reference", "note"} {
			if msg, ok := pe[k]; ok {
				if k == "amount" && strings.Contains(msg, "more than") {
					k = "overpaid"
				}
				back("error=" + k)
				return
			}
		}
		back("error=amount")
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrInvoiceClosed):
		back("error=closed")
	case err != nil:
		log.Println("❌ RecordPayment error:", err)
		http.Error(w, "The payment could not be recorded. Please try again.", http.StatusInternalServerError)
	default:
		back("done=payment")
	}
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
