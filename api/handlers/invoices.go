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

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicemail"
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

	// Mail emails invoices to customers and EmailLog remembers sends and
	// the automatic-reminder setting (#64). Both nil without a database.
	Mail     *invoicemail.Mailer
	EmailLog InvoiceEmailLog
}

// InvoiceEmailLog is what the invoices page reads and changes about
// invoice emails (repository.InvoiceEmailStore).
type InvoiceEmailLog interface {
	LastSent(ctx context.Context, workspaceID int) (map[int]invoicemail.Sent, error)
	RemindersOn(ctx context.Context, workspaceID int) (bool, error)
	SetReminders(ctx context.Context, workspaceID int, on bool) error
}

// WithEmail turns on emailing invoices from the page.
func (h *InvoicesHandler) WithEmail(m *invoicemail.Mailer, log InvoiceEmailLog) *InvoicesHandler {
	h.Mail, h.EmailLog = m, log
	return h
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
	case strings.HasPrefix(r.URL.Path, "/invoices/") && strings.HasSuffix(r.URL.Path, "/dates") && r.Method == http.MethodPost:
		h.setDates(w, r)
	case strings.HasPrefix(r.URL.Path, "/invoices/") && strings.Contains(r.URL.Path, "/payments") && r.Method == http.MethodPost:
		h.payments(w, r)
	case strings.HasPrefix(r.URL.Path, "/invoices/") && strings.HasSuffix(r.URL.Path, "/email") && r.Method == http.MethodPost:
		h.email(w, r)
	case r.URL.Path == "/invoices/reminders" && r.Method == http.MethodPost:
		h.setReminders(w, r)
	case r.URL.Path == "/invoices" || strings.HasSuffix(r.URL.Path, "/status"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (h *InvoicesHandler) list(w http.ResponseWriter, r *http.Request) {
	// The payment form carries a one-time key. A page restored by Back
	// would resend the old one, so it is always fetched fresh (#583).
	w.Header().Set("Cache-Control", "private, no-store")
	data := &render.RenderData{Title: "Invoices", Description: "Bills for customer orders", Page: "invoices"}
	view := &data.Invoices
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		view.Business = acct.Workspace.Name
	}

	// The invoice a link asked for is listed however old it is.
	var asked []int
	if id, err := strconv.Atoi(r.URL.Query().Get("id")); err == nil && id > 0 {
		asked = append(asked, id)
	}
	if h.Invoices == nil {
		view.Unavailable = true
	} else if invoices, err := h.Invoices.ListInvoices(r.Context(), workspaceID(r), asked...); err != nil {
		log.Println("❌ ListInvoices error:", err)
		view.Unavailable = true
	} else {
		today := h.Invoices.Today(r.Context())
		var sent map[int]invoicemail.Sent
		if h.EmailLog != nil {
			if sent, err = h.EmailLog.LastSent(r.Context(), workspaceID(r)); err != nil {
				log.Println("❌ invoice emails:", err) // the list still shows
			}
		}
		for _, inv := range invoices {
			row := invoiceRow(inv, today)
			if e, ok := sent[inv.ID]; ok {
				row.LastEmailed = lastEmailed(e, h.Invoices.Location())
			}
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
						view.Notice = fmt.Sprintf("Payment recorded. %s still due on %s.", businessCurrency(r).Format(row.Balance), row.Code)
					}
				case "dates":
					view.Notice = row.Code + " is now issued " + row.IssueDate + " and due " + row.DueDate + "."
				case "payment_removed":
					view.Notice = "Payment removed from " + row.Code + "."
				case "emailed":
					view.Notice = row.Code + " was emailed to " + row.CustomerEmail + "."
				case "reminded":
					view.Notice = "Payment reminder for " + row.Code + " was emailed to " + row.CustomerEmail + "."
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
		view.Today = h.Invoices.Today(r.Context()).Format("2006-01-02")
		view.PaymentKey = newFormToken()
	}
	view.MailOn = h.Mail.Enabled()
	if acct, ok := AccountFrom(r.Context()); ok {
		view.CanManage = acct.CanManageTeam()
	}
	if view.MailOn && h.EmailLog != nil {
		if on, err := h.EmailLog.RemindersOn(r.Context(), workspaceID(r)); err == nil {
			view.AutoReminders = on
		}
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
	if status == domain.InvoiceStatusVoid && !canReverse(r) {
		http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&error=role", id), http.StatusSeeOther)
		return
	}

	err = h.Invoices.SetInvoiceStatus(r.Context(), workspaceID(r), id, status)
	switch {
	case errors.Is(err, repository.ErrDrawerClosed):
		http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&error=drawer_closed", id), http.StatusSeeOther)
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

// setDates handles POST /invoices/{id}/dates. It moves the sale to another
// day in the books, so it is for owners and admins.
func (h *InvoicesHandler) setDates(w http.ResponseWriter, r *http.Request) {
	if h.Invoices == nil {
		http.Error(w, "Invoices are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/invoices/"), "/dates"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	back := func(q string) { http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&%s", id, q), http.StatusSeeOther) }
	if !canReverse(r) {
		back("error=dates_role")
		return
	}
	// A date that can't be read stays zero, which the service refuses.
	issue, _ := time.Parse(time.DateOnly, strings.TrimSpace(r.PostFormValue("issue_date")))
	due, _ := time.Parse(time.DateOnly, strings.TrimSpace(r.PostFormValue("due_date")))
	var by domain.User
	if acct, ok := AccountFrom(r.Context()); ok {
		by = acct.User
	}
	err = h.Invoices.SetInvoiceDates(r.Context(), workspaceID(r), id, issue, due, by)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrInvoiceDates):
		back("error=dates")
	case errors.Is(err, repository.ErrInvoiceBeforeOrder):
		back("error=dates_order")
	case errors.Is(err, repository.ErrStatusChange):
		back("error=closed")
	case errors.Is(err, repository.ErrHasPayments):
		back("error=dates_paid")
	case errors.Is(err, repository.ErrInvoiceSalePosted):
		back("error=dates_sale")
	case errors.Is(err, accounting.ErrPeriodClosed):
		back("error=dates_period")
	case err != nil:
		log.Println("❌ SetInvoiceDates error:", err)
		http.Error(w, "The dates could not be changed. Please try again.", http.StatusInternalServerError)
	default:
		back("done=dates")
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
	row.IssueISO, row.DueISO, row.OrderDate = inv.IssueDate.Format(time.DateOnly), inv.DueDate.Format(time.DateOnly), inv.Order.OrderDate.Format(day)
	row.CustomerEmail = strings.TrimSpace(c.Email)
	row.CanRemind = row.Open && row.Balance > 0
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
	row.Subtotal, row.ItemDiscounts, row.Discount, row.TaxRate, row.Tax, row.TaxName, row.TaxInclusive = o.Subtotal, o.ItemDiscounts(), o.GivenDiscount(), o.TaxRate, o.Tax, o.TaxName, o.TaxInclusive
	row.TaxRemoved = o.TaxRemoved
	if inv.Tax.Number != "" {
		row.SellerNumber, row.SellerNumberLabel = inv.Tax.Number, inv.Tax.NumberLabel
	}
	row.Breakdown = row.ItemDiscounts > 0 || row.Discount > 0 || row.TaxRemoved > 0 || (row.Tax > 0 && !row.TaxInclusive) || o.HasTaxCategories()
	row.TaxAdded, row.TaxNotes = o.TaxLines()
	return row
}

// canReverse reports whether the account may take money or a bill back:
// remove a recorded payment or void an invoice. Like reversing a sale,
// that is for owners and admins (#547). Local mode (no accounts) may.
func canReverse(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return !ok || acct.CanManageTeam()
}

// invoiceErrors are messages for ?error= on the invoices page.
var invoiceErrors = map[string]string{
	"status":           "Only unpaid invoices can be marked paid or voided.",
	"dates":            "Enter an issue date that isn't in the future, and a due date on or after it, within 5 years.",
	"dates_order":      "An invoice can't be dated before its order.",
	"dates_paid":       "This invoice has payments, so its dates can't be changed.",
	"dates_sale":       "This invoice belongs to a register sale, so it keeps the sale's date.",
	"dates_period":     "Your books are closed for one of those dates. Reopen them first, then change the date.",
	"dates_role":       "Only an owner or administrator can change an invoice's dates.",
	"has_payments":     "This invoice has payments. Remove them before voiding it.",
	"closed":           "This invoice is already paid or void.",
	"amount":           "Enter the amount received, up to the balance due.",
	"money":            "The amount couldn't be read, so nothing was saved. Enter it in your business's own currency, without another currency's symbol.",
	"overpaid":         "That's more than the balance due. Enter the balance or less.",
	"paid_on":          "Enter the day the money was received (not in the future).",
	"method":           "Choose how they paid.",
	"reference":        "Keep the reference under 100 characters.",
	"note":             "Keep the note under 500 characters.",
	"drawer_closed":    "The cash drawer is closed for the payment date.",
	"request_key":      "This form expired. Reload the page and try again.",
	"request_key_used": "That form was already used to record a payment, and this one is different, so nothing new was saved. Reload the page and check the invoice's payments before trying again.",
	"no_payment":       "That payment was already removed.",
	"payment_posted":   "This payment is part of a sale that is already in the books. To undo it, refund or void the sale from the order.",
	"role":             "Only an owner or administrator can remove a payment or void an invoice.",
	"no_email":         "This customer has no email address. Add one on their customer page, then try again.",
	"not_open":         "Only unpaid invoices can get a payment reminder.",
	"void_email":       "Void invoices can't be emailed.",
	"mail_off":         "Email isn't set up on this server yet, so invoices can't be emailed. Download the PDF instead.",
	"mail_repeat":      "That email was just sent, or is being sent now, so it wasn't sent twice. To send it again, wait a minute.",
	"mail_limit":       "Too many invoice emails in the last hour. Please try again later.",
	"mail_note":        "Keep the note under 1,000 characters.",
	"mail_failed":      "The email could not be sent. Please try again in a moment.",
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
		if !canReverse(r) {
			back("error=role")
			return
		}
		err = h.Invoices.RemovePayment(r.Context(), workspaceID(r), id, pid)
		switch {
		case errors.Is(err, repository.ErrDrawerClosed):
			back("error=drawer_closed")
		case errors.Is(err, repository.ErrPaymentPosted):
			back("error=payment_posted")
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

	typed, err := typedMoney(r, r.PostFormValue("amount"))
	if err != nil {
		back("error=money")
		return
	}
	in := services.PaymentInput{
		Amount: services.ParseAmount(typed), Method: r.PostFormValue("method"),
		Reference: r.PostFormValue("reference"), Note: r.PostFormValue("note"),
		RequestKey: strings.TrimSpace(r.PostFormValue("requestKey")),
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
	case errors.Is(err, repository.ErrDrawerClosed):
		back("error=drawer_closed")
	case errors.As(err, &pe):
		for _, k := range []string{"amount", "paid_on", "method", "reference", "note", "request_key", "request_key_used"} {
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

// email sends one invoice to its customer: POST /invoices/{id}/email with
// kind=reminder for a payment reminder and an optional note.
func (h *InvoicesHandler) email(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/invoices/"), "/email"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	back := func(q string) { http.Redirect(w, r, fmt.Sprintf("/invoices?id=%d&%s", id, q), http.StatusSeeOther) }
	if h.Mail == nil || h.Invoices == nil {
		back("error=mail_off")
		return
	}
	req := invoicemail.Request{
		WorkspaceID: workspaceID(r),
		InvoiceID:   id,
		Reminder:    r.PostFormValue("kind") == "reminder",
		Message:     r.PostFormValue("message"),
	}
	if acct, ok := AccountFrom(r.Context()); ok {
		req.SentBy = acct.User.Email
		if acct.Workspace != nil {
			req.Business = acct.Workspace.Name
		}
	}
	allowSlowSend(w)
	_, err = h.Mail.Send(r.Context(), req)
	switch {
	case errors.Is(err, invoicemail.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, invoicemail.ErrNoEmail):
		back("error=no_email")
	case errors.Is(err, invoicemail.ErrNotOpen):
		back("error=not_open")
	case errors.Is(err, invoicemail.ErrVoid):
		back("error=void_email")
	case errors.Is(err, invoicemail.ErrMailOff):
		back("error=mail_off")
	case errors.Is(err, invoicemail.ErrJustSent):
		back("error=mail_repeat")
	case errors.Is(err, invoicemail.ErrRateLimit):
		back("error=mail_limit")
	case errors.Is(err, invoicemail.ErrMessageTooLong):
		back("error=mail_note")
	case err != nil:
		log.Printf("❌ email invoice %d: %v", id, err)
		back("error=mail_failed")
	case req.Reminder:
		back("done=reminded")
	default:
		back("done=emailed")
	}
}

// setReminders turns automatic overdue reminders on or off (owners and
// admins): POST /invoices/reminders with on=1 or on=0.
func (h *InvoicesHandler) setReminders(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can change invoice reminders.", http.StatusForbidden)
		return
	}
	if h.EmailLog == nil {
		http.Error(w, "Invoices are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	on := r.PostFormValue("on") == "1"
	if err := h.EmailLog.SetReminders(r.Context(), workspaceID(r), on); err != nil {
		log.Println("❌ set invoice reminders:", err)
		http.Error(w, "The setting could not be saved. Please try again.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/invoices", http.StatusSeeOther)
}

// lastEmailed describes an invoice's newest email for the detail card.
func lastEmailed(e invoicemail.Sent, loc *time.Location) string {
	what := "Emailed"
	switch e.Kind {
	case invoicemail.KindReminder:
		what = "Reminder emailed"
	case invoicemail.KindAuto1, invoicemail.KindAuto7:
		what = "Automatic reminder emailed"
	}
	if loc == nil {
		loc = time.UTC
	}
	s := what + " " + e.SentAt.In(loc).Format("Jan 2")
	if e.To != "" {
		s += " to " + e.To
	}
	return s
}
