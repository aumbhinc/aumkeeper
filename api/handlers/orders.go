package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// OrdersHandler serves the orders list (/orders), the add order form
// (/addorder) and status changes (POST /orders/{id}/status).
type OrdersHandler struct {
	Renderer  *render.Renderer
	Orders    *services.OrderService    // nil when no database is configured
	Customers *services.CustomerService // for the form's customer choices
	Products  *services.ProductService  // for the form's product choices
	Location  *time.Location            // for "today" in the form
	// Pickups declines online pickup orders cancelled from this page
	// (#760). Nil when no database is configured.
	Pickups *repository.PickupWorkflowRepository
}

// WithPickups sets the repository that declines online pickup orders.
func (h *OrdersHandler) WithPickups(p *repository.PickupWorkflowRepository) *OrdersHandler {
	h.Pickups = p
	return h
}

func NewOrdersHandler(
	r *render.Renderer,
	orders *services.OrderService,
	customers *services.CustomerService,
	products *services.ProductService,
	loc *time.Location,
) *OrdersHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &OrdersHandler{Renderer: r, Orders: orders, Customers: customers, Products: products, Location: loc}
}

func (h *OrdersHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/orders" && r.Method == http.MethodGet:
		h.list(w, r)
	case r.URL.Path == "/addorder" && r.Method == http.MethodGet:
		form := render.OrderForm{OrderDate: time.Now().In(config.BusinessLocation(r.Context(), h.Location)).Format(time.DateOnly)}
		// ?customer=<id> comes from a customer's "New order" button; a new
		// sale is otherwise to a walk-in customer.
		form.CustomerID, _ = strconv.Atoi(r.URL.Query().Get("customer"))
		form.WalkIn = form.CustomerID <= 0
		var errs map[string]string
		if r.URL.Query().Get("error") == "tax" {
			errs = map[string]string{"form": "Enter a " + businessTax(r).Inline() + " rate from 0 to 30, such as " + exampleRate(r) + "."}
		}
		form, repeatNotes := h.repeatOrder(r, form)
		h.renderFormWithNotes(w, r, http.StatusOK, form, errs, repeatNotes)
	case r.URL.Path == "/addorder" && r.Method == http.MethodPost:
		h.add(w, r)
	case r.URL.Path == "/addorder/tax" && r.Method == http.MethodPost:
		if r.PostFormValue("settings") != "" {
			// A tax settings page opened before it moved. Its form lacks
			// what the new one asks, so nothing is saved.
			http.Redirect(w, r, BusinessSettingsPath+"?moved=1", http.StatusSeeOther)
			return
		}
		h.setTaxRate(w, r)
	case r.URL.Path == "/addorder/tax" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		http.Redirect(w, r, BusinessSettingsPath, http.StatusSeeOther)
	case r.URL.Path == "/addorder/placed" && r.Method == http.MethodGet:
		h.placed(w, r)
	case r.URL.Path == "/addorder/startover" && r.Method == http.MethodPost:
		h.startOver(w, r)
	case r.URL.Path == "/addorder/products" && r.Method == http.MethodGet:
		h.saleProducts(w, r)
	case strings.HasPrefix(r.URL.Path, "/orders/") && strings.HasSuffix(r.URL.Path, "/status") && r.Method == http.MethodPost:
		h.setStatus(w, r)
	case strings.HasPrefix(r.URL.Path, "/orders/") && strings.HasSuffix(r.URL.Path, "/receipt") && r.Method == http.MethodGet:
		h.receipt(w, r)
	case strings.HasPrefix(r.URL.Path, "/orders/") && strings.HasSuffix(r.URL.Path, "/receipt") && r.Method == http.MethodPost:
		h.reverseSale(w, r)
	case r.URL.Path == "/orders" || r.URL.Path == "/addorder" || r.URL.Path == "/addorder/tax" || r.URL.Path == "/addorder/placed" || r.URL.Path == "/addorder/products" || r.URL.Path == "/addorder/startover" ||
		strings.HasSuffix(r.URL.Path, "/status") || strings.HasSuffix(r.URL.Path, "/receipt"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (h *OrdersHandler) list(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "Orders", Description: "Customer orders", Page: "orders"}
	view := &data.Orders
	if account, ok := AccountFrom(r.Context()); ok {
		view.CanManagePickup = account.CanManageTeam()
	}
	q := r.URL.Query()
	view.PickupOnly = q.Get("show") == "pickup"
	if view.PickupOnly {
		data.Title = "Open pickup orders"
	}
	// The order a link asked for is listed however old it is. A bad number
	// reads as 0: the newest page, and no extra order.
	asked, _ := strconv.Atoi(q.Get("id"))
	before, _ := strconv.Atoi(q.Get("before"))
	view.OlderPage = before > 0

	if h.Orders == nil {
		view.Unavailable = true
	} else if page, err := h.Orders.OrdersPage(r.Context(), workspaceID(r), before, asked, view.PickupOnly); err != nil {
		log.Println("❌ ListOrders error:", err)
		view.Unavailable = true
	} else {
		view.Older = page.Older
		for _, o := range page.Orders {
			view.Rows = append(view.Rows, orderRow(o))
			switch o.Status {
			case domain.OrderStatusOpen:
				view.Open++
			case domain.OrderStatusFulfilled:
				view.Fulfilled++
			case domain.OrderStatusCancelled:
				view.Cancelled++
			}
		}
	}

	if id, err := strconv.Atoi(q.Get("id")); err == nil {
		for i, row := range view.Rows {
			if row.ID == id {
				view.SelectedID = id
				view.Rows[i].Selected = true
				switch q.Get("done") {
				case "added":
					view.Notice = row.Code + " was placed."
				case domain.OrderStatusFulfilled:
					view.Notice = row.Code + " was marked fulfilled."
					if row.InvoiceID != 0 && !row.InvoiceVoid {
						// An order with no invoice gets one as it is
						// fulfilled (#1662); say where the sale now is,
						// never on a voided invoice.
						view.Notice = row.Code + " was marked fulfilled. Its sale is on " + row.InvoiceCode + "."
					}
				case domain.OrderStatusCancelled:
					view.Notice = row.Code + " was cancelled and its stock put back."
				}
			}
		}
	}
	if n := listNotice(r, services.ListOrders); n != "" {
		view.Notice = n
	}
	view.CanImport = h.Orders != nil && canManage(r)
	switch q.Get("error") {
	case "status":
		view.Error = "Only open orders can be fulfilled or cancelled."
	case "invoiced":
		view.Error = "This order has an invoice. Void the invoice before cancelling the order."
	case "pickup-reason":
		view.Error = "Give the customer a reason (up to 300 characters) to cancel an online pickup order."
	case "pickup-stage":
		view.Error = "This online pickup order changed or was already handed over, so it can't be cancelled from this page. Open the pickup queue to see where it stands."
	case "pickup-reused":
		view.Error = "That form was already used for a different step on this order, so nothing changed. Reload the page and try again."
	case "cancelled":
		view.Error = "A cancelled order cannot be invoiced."
	case "voided":
		view.Error = "This order's invoice was voided, and an order can't have a second invoice, so it was not marked fulfilled: its sale would be missing from your books. Nothing changed. If the customer is getting the goods, cancel this order and place a new one; marking the new one fulfilled issues its invoice."
	case "booksclosed":
		view.Error = "The books are closed for today's date, so this order could not be invoiced and marked fulfilled. Nothing changed."
	}
	// No order opens unless asked for: on a phone the card is a sheet
	// over the list. Wide screens show the first one from script.

	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.OK(w, "orders", data)
}

func (h *OrdersHandler) add(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderForm(w, r, http.StatusBadRequest, render.OrderForm{}, map[string]string{"form": "Invalid form submission."})
		return
	}
	acct, _ := AccountFrom(r.Context())

	form := render.OrderForm{
		OrderDate:     strings.TrimSpace(r.PostFormValue("orderDate")),
		Notes:         r.PostFormValue("notes"),
		Service:       strings.TrimSpace(r.PostFormValue("service")),
		OrderDiscount: strings.TrimSpace(r.PostFormValue("orderDiscount")),
		TaxExempt:     r.PostFormValue("taxExempt") != "",
		Token:         r.PostFormValue("token"),
	}
	if c := r.PostFormValue("customer"); c == "walkin" {
		form.WalkIn = true
	} else {
		form.CustomerID, _ = strconv.Atoi(c)
	}

	errs := map[string]string{}
	order := domain.Order{
		CreatedBy:   acct.User,
		WorkspaceID: workspaceID(r), CustomerID: form.CustomerID, WalkIn: form.WalkIn,
		Notes: form.Notes, TaxExempt: form.TaxExempt, ClientToken: form.Token,
		Service: form.Service,
	}
	if !domain.ValidOrderService(form.Service) {
		errs["service"] = "Choose Dine-in or Takeaway, or leave it blank."
	}

	productIDs, quantities, discounts, packs := r.PostForm["product"], r.PostForm["quantity"], r.PostForm["discount"], r.PostForm["pack"]
	discounted := form.TaxExempt
	for i, p := range productIDs {
		qty, disc := "", ""
		if i < len(quantities) {
			qty = strings.TrimSpace(quantities[i])
		}
		if i < len(discounts) {
			disc = strings.TrimSpace(discounts[i])
		}
		id, _ := strconv.Atoi(p)
		if id <= 0 && qty == "" {
			continue // blank row
		}
		packID := 0
		if i < len(packs) {
			packID, _ = strconv.Atoi(packs[i])
		}
		form.Lines = append(form.Lines, render.OrderLine{ProductID: id, PackID: packID, Quantity: qty, Discount: disc})
		n, err := strconv.Atoi(qty)
		if err != nil {
			errs["items"] = "Enter each quantity as a whole number, such as 3."
			continue
		}
		d, err := domain.ParseDiscountIn(businessCurrency(r), disc)
		if errors.As(err, new(*currency.InputError)) {
			errs["discount"] = err.Error()
			continue
		}
		if err != nil {
			errs["discount"] = "Enter each discount as a percentage or an amount, such as 10% or 2.50."
			continue
		}
		discounted = discounted || !d.IsZero()
		order.Items = append(order.Items, domain.OrderItem{ProductID: id, PackID: packID, Quantity: n, LineDiscount: d})
	}
	if d, err := domain.ParseDiscountIn(businessCurrency(r), form.OrderDiscount); errors.As(err, new(*currency.InputError)) {
		errs["discount"] = err.Error()
	} else if err != nil {
		errs["discount"] = "Enter the order discount as a percentage or an amount, such as 10% or 5.00."
	} else {
		order.OrderDiscount = d
		discounted = discounted || !d.IsZero()
	}
	if discounted && !acct.CanGiveDiscounts() {
		errs["discount"] = "Only an owner or admin can give discounts or remove " + businessTax(r).Inline() + "."
	}

	if form.OrderDate != "" {
		d, err := time.Parse(time.DateOnly, form.OrderDate)
		if err != nil {
			errs["orderDate"] = "Enter a date such as 2026-12-06."
		}
		order.OrderDate = d
	}

	// "Charge" takes the payment now; anything else places the order to
	// be invoiced and paid later.
	charge := r.PostFormValue("action") == "charge"
	var sale services.SaleInput
	if charge {
		// The one-time key is what stops a double tap from charging twice;
		// the database skips the check for an empty key, so refuse one here
		// before anything is written. The form shows a fresh key again.
		if strings.TrimSpace(form.Token) == "" {
			form.Token = ""
			errs["form"] = "This sale form is missing its one-time key, so nothing was charged. Reload the page and try again."
		}
		methods, amounts, refs := r.PostForm["payMethod"], r.PostForm["payAmount"], r.PostForm["payRef"]
		for i, m := range methods {
			p := services.PaymentInput{Method: m}
			if i < len(amounts) {
				typed, err := typedMoney(r, amounts[i])
				if err != nil {
					errs["form"] = err.Error()
				}
				p.Amount = services.ParseAmount(typed)
			}
			if i < len(refs) {
				p.Reference = refs[i]
			}
			sale.Payments = append(sale.Payments, p)
		}
		// No payments is only right for a sale that comes to $0.00; the
		// server checks the payments against the total it works out.
		typed, err := typedMoney(r, r.PostFormValue("tendered"))
		if err != nil {
			errs["form"] = err.Error()
		}
		sale.Tendered = services.ParseAmount(typed)
	}

	if len(errs) > 0 {
		h.renderForm(w, r, http.StatusUnprocessableEntity, form, errs)
		return
	}

	var created domain.Order
	var err error
	if charge {
		created, err = h.Orders.CreateSale(r.Context(), order, sale, acct.User)
	} else {
		created, err = h.Orders.CreateOrder(r.Context(), order)
	}
	var fe *services.FieldError
	var placed *services.AlreadyPlacedError
	var wrongDay *services.SaleDateError
	switch {
	case errors.As(err, &wrongDay):
		// The page was open past midnight, or the date was typed: nothing
		// was charged. Show the form again, dated today, to charge again.
		form.OrderDate = wrongDay.Today.Format(time.DateOnly)
		h.renderForm(w, r, http.StatusUnprocessableEntity, form, map[string]string{"orderDate": wrongDay.Error()})
		return
	case errors.As(err, &placed):
		// The same form came in twice (a double tap or a resubmit after a
		// slow network): show what the first one placed.
		log.Printf("ℹ️ Order form submitted again; already placed as id=%d", placed.OrderID)
		if differs := h.differsFromPlaced(r, placed.OrderID, order, sale, charge); differs != "" {
			http.Redirect(w, r, fmt.Sprintf("/orders/%d/receipt?again=%s", placed.OrderID, differs), http.StatusSeeOther)
		} else if charge {
			http.Redirect(w, r, fmt.Sprintf("/orders/%d/receipt?again=1", placed.OrderID), http.StatusSeeOther)
		} else {
			http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&done=added", placed.OrderID), http.StatusSeeOther)
		}
		return
	case errors.Is(err, repository.ErrDrawerClosed):
		h.renderForm(w, r, http.StatusConflict, form, map[string]string{"form": "Today's cash drawer is closed. See the recorded close in Cash drawer."})
		return
	case errors.Is(err, accounting.ErrPeriodClosed):
		// The sale's date is in a closed period (#587): nothing was saved.
		h.renderForm(w, r, http.StatusUnprocessableEntity, form, map[string]string{"form": err.Error() + " Nothing was charged."})
		return
	case errors.Is(err, repository.ErrKeyClosed):
		// The sale comes back with its used-up key: the page then asks the
		// cashier whether to keep it, and only then gives it a new one.
		h.renderForm(w, r, http.StatusConflict, form, map[string]string{"key": "used",
			"form": "This sale was already parked or started over, so nothing was charged. It is still here."})
		return
	case errors.As(err, &fe):
		h.renderForm(w, r, http.StatusUnprocessableEntity, form, map[string]string{fe.Field: fe.Msg})
		return
	case err != nil:
		log.Println("❌ CreateOrder error:", err)
		h.renderForm(w, r, http.StatusInternalServerError, form, map[string]string{"form": "The order could not be saved, and nothing was charged. Please try again."})
		return
	}

	if charge {
		log.Printf("✅ Sale completed: id=%d %s total=%.2f", created.ID, created.Code(), created.Total)
		setSaleSignal(w, r, workspaceID(r), acct.User.ID, created.ID, time.Now())
		http.Redirect(w, r, saleReceiptPath(created.ID), http.StatusSeeOther)
		return
	}
	log.Printf("✅ Order created: id=%d %s", created.ID, created.Code())
	http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&done=added", created.ID), http.StatusSeeOther)
}

// differsFromPlaced says how a sale sent again differs from the order its
// one-time key placed (sentMore and so on), or "" when it doesn't. Payments
// are compared by method, each as the amount kept: the cash handed over and
// the change don't matter, nor does the order they were entered in.
func (h *OrdersHandler) differsFromPlaced(r *http.Request, orderID int, sent domain.Order, sale services.SaleInput, charge bool) string {
	placed, err := h.Orders.GetOrder(r.Context(), workspaceID(r), orderID)
	if err != nil {
		log.Println("❌ GetOrder error:", err)
		return sentCheck
	}
	if state := saleStateOf(placed); state == saleCancelled || state == saleGivenBack {
		return sentGone
	}
	type sold struct{ product, pack int }
	left := map[sold]int{}
	for _, it := range placed.Items {
		left[sold{it.ProductID, it.PackID}] += it.Quantity
	}
	for _, it := range sent.Items {
		left[sold{it.ProductID, it.PackID}] -= it.Quantity
	}
	more, fewer := false, false
	for _, n := range left {
		more, fewer = more || n < 0, fewer || n > 0
	}
	switch {
	case more && fewer:
		return sentMixed
	case more:
		return sentMore
	case fewer:
		return sentFewer
	case !charge:
		return ""
	}
	if state, _ := paymentState(placed.Total, placed.Paid()); state != "paid" {
		taken := int64(0)
		for _, p := range sale.Payments {
			taken += domain.Cents(p.Amount)
		}
		if taken != domain.Cents(placed.Total) {
			return sentAmount // it was priced differently: a discount, say
		}
		return sentUnpaid
	}
	cents := map[string]int64{}
	for _, p := range placed.Payments {
		cents[p.Method] += domain.Cents(p.Amount)
	}
	for _, p := range sale.Payments {
		cents[p.Method] -= domain.Cents(p.Amount)
	}
	differs, total := "", int64(0)
	for _, c := range cents {
		total += c
		if c != 0 {
			differs = sentTender
		}
	}
	if total != 0 {
		return sentAmount
	}
	return differs
}

// receipt shows a placed order as a receipt (GET /orders/{id}/receipt):
// where a sale lands once it is paid, ready to print or start the next.
// paymentState says how much of a sale has been collected. A sale with
// nothing owed is paid; otherwise it is partial when some money has come in
// and unpaid when none has. Balance is what is still owed.
func paymentState(total, paid float64) (string, float64) {
	t, p := domain.Cents(total), domain.Cents(paid)
	switch {
	case t <= 0 || p >= t:
		return "paid", 0
	case p > 0:
		return "partial", domain.Dollars(t - p)
	default:
		return "unpaid", domain.Dollars(t)
	}
}

// justSold reports whether a receipt view is the moment a counter sale was
// completed: the sale signal from checkout was on it (see sale_signal.go),
// and the order is handed over and paid in full, not a repeat submit or a
// refund or void view.
func justSold(o domain.Order, state string, signalled, again, reversal bool) bool {
	return signalled && o.Channel == domain.OrderChannelCounter && o.Status == domain.OrderStatusFulfilled &&
		state == "paid" && !again && !reversal && len(o.Reversals) == 0
}

func (h *OrdersHandler) receipt(w http.ResponseWriter, r *http.Request) {
	h.receiptWithReversal(w, r, nil, "")
}

func (h *OrdersHandler) receiptWithReversal(w http.ResponseWriter, r *http.Request, quote *domain.SaleReversal, reversalError string) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/orders/"), "/receipt"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	o, err := h.Orders.GetOrder(r.Context(), workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ GetOrder error:", err)
		http.Error(w, "The receipt could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}

	data := &render.RenderData{Title: "Receipt " + o.Code(), Description: "Sale receipt", Page: "receipt"}
	rc := &data.Orders.Receipt
	rc.Order = orderRow(o)
	rc.Placed = o.CreatedAt.In(config.BusinessLocation(r.Context(), h.Location)).Format("Jan 2, 2006, 3:04 PM")
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		rc.Business, rc.SellerTax = acct.Workspace.Name, currency.TaxFor(acct.Workspace.Country, o.TaxName, o.SellerTaxNumber)
	}
	rc.Paid = o.Paid()
	rc.PaymentState, rc.Balance = paymentState(o.Total, rc.Paid)
	rc.FirstSale = o.Number == 1
	rc.ReversalRecorded = r.URL.Query().Get("reversed") == "1"
	rc.ReversalError = reversalError
	rc.Quote = quote
	for _, reversal := range o.Reversals {
		label := "Refund"
		if reversal.Kind == domain.SaleVoid {
			label = "Void"
		}
		row := render.ReceiptReversal{
			Date: reversal.Date.Format(time.DateOnly), Method: label, Amount: domain.Dollars(reversal.NetCents + reversal.TaxCents),
			Note: reversal.Reason,
		}
		for _, line := range reversal.Lines {
			returned := render.ReturnLine{Name: line.Name, Quantity: line.Quantity, Restock: line.Restocked}
			if line.ProductID > 0 {
				returned.Href = fmt.Sprintf("/products/%d", line.ProductID)
			}
			row.Lines = append(row.Lines, returned)
		}
		rc.Reversals = append(rc.Reversals, row)
	}
	sameDay := o.OrderDate.Format(time.DateOnly) == time.Now().In(config.BusinessLocation(r.Context(), h.Location)).Format(time.DateOnly)
	if acct, ok := AccountFrom(r.Context()); ok && acct.CanManageTeam() && o.Status == domain.OrderStatusFulfilled &&
		o.InvoiceID != 0 && domain.Cents(rc.Paid) == domain.Cents(o.Total) {
		for _, item := range o.Items {
			if remaining := item.Quantity - item.Reversed; remaining > 0 {
				rc.ReturnItems = append(rc.ReturnItems, render.ReceiptReturnItem{ID: item.ID, Name: item.Name, Sold: item.Quantity, Returned: item.Reversed, Available: remaining, MadeToOrder: item.MadeToOrder})
			}
		}
		if len(rc.ReturnItems) != 0 {
			rc.ReturnToken = newFormToken()
			rc.CanVoid = len(o.Reversals) == 0 && sameDay
		}
	}
	if quote != nil {
		for _, tender := range quote.Tenders {
			rc.QuotePayments = append(rc.QuotePayments, render.InvoicePaymentRow{
				Method: domain.PaymentMethodLabel(tender.Method), Amount: domain.Dollars(tender.Cents),
			})
		}
		// Each item being returned, in sale order, with whether it goes back
		// to stock. The refund total is shown before anything is recorded.
		for _, item := range o.Items {
			if ri, ok := quote.Items[item.ID]; ok && ri.Quantity > 0 {
				rc.QuoteLines = append(rc.QuoteLines, render.ReturnLine{Name: item.Name, Quantity: ri.Quantity, Restock: ri.Restock})
			}
		}
		rc.QuoteTotal = domain.Dollars(quote.NetCents + quote.TaxCents)
	}
	rc.Again = r.URL.Query().Get("again") != ""
	account, signedIn := AccountFrom(r.Context())
	if rc.Warn = receiptWarning(o, r.URL.Query().Get("again"), receiptViewer{
		Manager: !signedIn || account.CanManageTeam(), RefundForm: rc.ReturnToken != "", SameDay: sameDay,
	}, businessCurrency(r)); rc.Warn != nil {
		rc.Differs = r.URL.Query().Get("again") // stays through the refund's review
	}
	signalled := false
	if acct, ok := AccountFrom(r.Context()); ok && r.Method == http.MethodGet {
		signalled = takeSaleSignal(w, r, workspaceID(r), acct.User.ID, o.ID, time.Now())
	}
	rc.JustSold = justSold(o, rc.PaymentState, signalled, rc.Again, rc.ReversalRecorded || quote != nil || reversalError != "")
	for _, p := range o.Payments {
		rc.Payments = append(rc.Payments, render.InvoicePaymentRow{
			ID: p.ID, Date: p.PaidOn.Format("Jan 2, 2006"), Amount: p.Amount, Method: domain.PaymentMethodLabel(p.Method),
			Reference: p.Reference, Note: p.Note, By: p.RecordedBy,
		})
		if p.Method == domain.PayCash {
			rc.Change += changeFromNote(p.Note)
		}
	}
	if o.InvoiceID != 0 {
		rc.PDFURL = fmt.Sprintf("/invoices/%d.pdf", o.InvoiceID)
	}
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	if reversalError != "" {
		h.Renderer.RenderStatus(w, http.StatusUnprocessableEntity, "receipt", data)
		return
	}
	h.Renderer.OK(w, "receipt", data)
}

func (h *OrdersHandler) reverseSale(w http.ResponseWriter, r *http.Request) {
	account, ok := AccountFrom(r.Context())
	if !ok || !account.CanManageTeam() {
		http.Error(w, "An owner or administrator must record the reversal.", http.StatusForbidden)
		return
	}
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/orders/"), "/receipt"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid reversal form.", http.StatusBadRequest)
		return
	}
	request := domain.SaleReversal{
		Token: r.PostForm.Get("token"), Kind: r.PostForm.Get("kind"),
		Reason: strings.TrimSpace(r.PostForm.Get("reason")), Confirmation: r.PostForm.Get("confirmation"),
		Items: make(map[int]domain.ReturnItem),
	}
	request.Quote = request.Confirmation == ""
	if request.Kind == domain.SaleRefund {
		for key, values := range r.PostForm {
			itemKey, ok := strings.CutPrefix(key, "quantity-")
			if !ok {
				continue
			}
			if len(values) != 1 {
				http.Error(w, "Invalid return quantity.", http.StatusBadRequest)
				return
			}
			line, lineErr := strconv.Atoi(itemKey)
			quantity, quantityErr := strconv.Atoi(values[0])
			if lineErr != nil || line <= 0 || quantityErr != nil || quantity < 0 {
				http.Error(w, "Invalid return quantity.", http.StatusBadRequest)
				return
			}
			if quantity > 0 {
				request.Items[line] = domain.ReturnItem{Quantity: quantity, Restock: r.PostForm.Get("restock-"+itemKey) == "1"}
			}
		}
	}
	result, err := h.Orders.ReverseSale(r.Context(), account.Workspace.ID, id, account.User, request)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrReversalRole):
		http.Error(w, "An owner or administrator must record the reversal.", http.StatusForbidden)
	case errors.Is(err, repository.ErrDrawerClosed):
		h.receiptWithReversal(w, r, nil, "Today's cash drawer is closed. Record the reversal on the next business day.")
	case errors.Is(err, accounting.ErrPeriodClosed):
		h.receiptWithReversal(w, r, nil, err.Error()+" Nothing was recorded.")
	case errors.Is(err, repository.ErrInvalidReversal):
		h.receiptWithReversal(w, r, nil, "The reversal could not be recorded. Check the remaining quantities and review it again.")
	case err != nil:
		log.Printf("record sale reversal: %v", err)
		http.Error(w, "The reversal could not be recorded. Try again.", http.StatusInternalServerError)
	case request.Quote && result.ID == 0:
		h.receiptWithReversal(w, r, &result, "")
	default:
		to := fmt.Sprintf("/orders/%d/receipt?reversed=1", id)
		if again := r.URL.Query().Get("again"); again != "" {
			// Keep saying what is still to be rung up, but not once some
			// items were given back as advised.
			o, err := h.Orders.GetOrder(r.Context(), account.Workspace.ID, id)
			if again == sentTender || again == sentAmount || err == nil && saleStateOf(o) == saleGivenBack {
				to += "&again=" + url.QueryEscape(again)
			}
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

// placed answers whether an order form's one-time key already placed an
// order (GET /addorder/placed?token=…): {"id": 12} or {"id": 0}, with
// "closed" when the sale was parked or started over instead. The sale
// page asks before bringing back a sale it kept, so a sale that went
// through is not shown again as if it hadn't.
func (h *OrdersHandler) placed(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := h.Orders.PlacedWith(r.Context(), workspaceID(r), r.URL.Query().Get("token"))
	if err != nil {
		log.Println("❌ PlacedWith error:", err)
		http.Error(w, "Please try again.", http.StatusInternalServerError)
		return
	}
	closed := false
	if id == 0 {
		if closed, err = h.Orders.KeyClosed(r.Context(), workspaceID(r), r.URL.Query().Get("token")); err != nil {
			log.Println("❌ KeyClosed error:", err)
			http.Error(w, "Please try again.", http.StatusInternalServerError)
			return
		}
	}
	h.writePlaced(w, r, id, closed)
}

// startOver uses up an order form's one-time key before the sale page
// throws its sale away (POST /addorder/startover, token=…), so a charge
// still on its way can't be recorded as well. It answers as placed does.
func (h *OrdersHandler) startOver(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	id, err := h.Orders.StartOver(r.Context(), workspaceID(r), r.PostFormValue("token"), acct.User)
	switch {
	case errors.Is(err, services.ErrSaleKey):
		http.Error(w, "This sale form has no one-time key.", http.StatusBadRequest)
		return
	case errors.Is(err, repository.ErrTooManyKeys):
		http.Error(w, "Too many sales were started over in the last hour.", http.StatusTooManyRequests)
		return
	}
	if err != nil {
		log.Println("❌ StartOver error:", err)
		http.Error(w, "Please try again.", http.StatusInternalServerError)
		return
	}
	h.writePlaced(w, r, id, id == 0)
}

func (h *OrdersHandler) writePlaced(w http.ResponseWriter, r *http.Request, id int, closed bool) {
	code := ""
	if id > 0 {
		if o, err := h.Orders.GetOrder(r.Context(), workspaceID(r), id); err == nil {
			code = o.Code()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{"id": id, "code": code}
	if closed {
		out["closed"] = true
	}
	_ = json.NewEncoder(w).Encode(out)
}

// changeFromNote reads the change given from a cash payment's note
// ("Cash handed over $40.00, change $7.32", in the business's currency), or 0.
func changeFromNote(note string) float64 {
	for _, cur := range currency.All() {
		if _, after, ok := strings.Cut(note, "change "+cur.Symbol); ok {
			return services.ParseAmount(after)
		}
	}
	return 0
}

// setTaxRate saves the workspace's sales tax rate (POST /addorder/tax),
// for whoever may change the financial settings (#1535). The new order page sends it in the background
// (Accept: application/json) and keeps the sale in progress; without
// JavaScript it comes back to the page.
func (h *OrdersHandler) setTaxRate(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	acct, _ := AccountFrom(r.Context())
	forbidden := func() {
		msg := "Only an owner, or an admin an owner has allowed, can change the " + businessTax(r).Inline() + " rate."
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `{"error":%q}`, msg)
			return
		}
		http.Error(w, msg, http.StatusForbidden)
	}
	if !acct.CanChangeFinance() {
		forbidden()
		return
	}
	raw := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(r.PostFormValue("rate")), "%"))
	rate := 0.0
	err := services.ErrTaxRate
	if raw == "" {
		err = nil
	} else if v, perr := strconv.ParseFloat(raw, 64); perr == nil {
		rate, err = v, nil
	}
	if err == nil {
		err = h.Orders.SetTaxRate(r.Context(), workspaceID(r), acct.User.ID, rate)
	}
	asJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	switch {
	case errors.Is(err, services.ErrTaxRate):
		if asJSON {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":%q}`, "Enter a rate from 0 to 30, such as "+exampleRate(r)+".")
			return
		}
		http.Redirect(w, r, "/addorder?error=tax", http.StatusSeeOther)
		return
	case errors.Is(err, repository.ErrNotFound): // not allowed any more
		forbidden()
		return
	case err != nil:
		log.Println("❌ SetTaxRate error:", err)
		http.Error(w, "The tax rate could not be saved. Please try again.", http.StatusInternalServerError)
		return
	}
	log.Printf("✅ Sales tax rate set to %.3f%% for workspace %d", rate, workspaceID(r))
	if asJSON {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"rate":%s}`, strconv.FormatFloat(math.Round(rate*1000)/1000, 'f', -1, 64))
		return
	}
	http.Redirect(w, r, "/addorder", http.StatusSeeOther)
}

func (h *OrdersHandler) setStatus(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/orders/"), "/status"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	status := r.PostFormValue("status")

	err = h.Orders.SetOrderStatus(r.Context(), workspaceID(r), id, status)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrPickupDeclineRequired):
		h.declinePickup(w, r, id)
	case errors.Is(err, repository.ErrPickupHandoffRequired):
		if acct, ok := AccountFrom(r.Context()); ok && acct.CanManageTeam() {
			http.Redirect(w, r, fmt.Sprintf("%s#pickup-%d", PickupQueuePath, id), http.StatusSeeOther)
		} else {
			http.Error(w, "A manager must collect this order in the pickup queue.", http.StatusForbidden)
		}
	case errors.Is(err, services.ErrOrderStatus):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=status", id), http.StatusSeeOther)
	case errors.Is(err, services.ErrOrderInvoiced):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=invoiced", id), http.StatusSeeOther)
	case errors.Is(err, services.ErrOrderInvoiceVoided):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=voided", id), http.StatusSeeOther)
	case errors.Is(err, accounting.ErrPeriodClosed):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=booksclosed", id), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ SetOrderStatus error:", err)
		http.Error(w, "The order could not be updated. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&done=%s", id, status), http.StatusSeeOther)
	}
}

// declinePickup cancels an online pickup order the way the pickup queue
// declines it (#524, #760): owners and admins only, from a stage that
// allows it (any stage before the handoff), with a reason the customer is shown, the
// version the page showed and a stable event ID, so a repeated submit
// changes nothing.
func (h *OrdersHandler) declinePickup(w http.ResponseWriter, r *http.Request, id int) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() || acct.Workspace == nil {
		http.Error(w, "Only an owner or admin can cancel an online pickup order.", http.StatusForbidden)
		return
	}
	if h.Pickups == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	version, err := strconv.Atoi(r.PostFormValue("version"))
	if err != nil || version < 0 {
		version = -1 // can't match: refused as changed
	}
	_, err = h.Pickups.Transition(r.Context(), acct.Workspace.ID, id, repository.PickupAction{
		Action: "decline", Version: version, EventKey: r.PostFormValue("event"),
		Reason: r.PostFormValue("reason"), Actor: acct.User,
	})
	switch {
	case err == nil: // a replay returns the earlier result: still cancelled
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&done=%s", id, domain.OrderStatusCancelled), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrPickupReason):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=pickup-reason", id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrOrderInvoiced):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=invoiced", id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrPickupKeyReused):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=pickup-reused", id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrStatusChange):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=pickup-stage", id), http.StatusSeeOther)
	default:
		log.Printf("decline pickup order=%d from Orders: %v", id, err)
		http.Error(w, "The order could not be updated. Please try again.", http.StatusInternalServerError)
	}
}

func (h *OrdersHandler) renderForm(w http.ResponseWriter, r *http.Request, status int, form render.OrderForm, errs map[string]string) {
	h.renderFormWithNotes(w, r, status, form, errs, nil)
}

// renderFormWithNotes is renderForm with notes about a repeated order.
func (h *OrdersHandler) renderFormWithNotes(w http.ResponseWriter, r *http.Request, status int, form render.OrderForm, errs map[string]string, notes []string) {
	data := &render.RenderData{
		Title:       "New sale",
		Description: "Ring up a sale or place an order for a customer",
		Page:        "addorder",
		Errors:      errs,
	}
	view := &data.Orders
	if form.Token == "" {
		form.Token = newFormToken()
	}
	view.Form = form
	view.RepeatNotes = notes
	view.Today = time.Now().In(config.BusinessLocation(r.Context(), h.Location)).Format(time.DateOnly)
	for len(view.Form.Lines) < 3 {
		view.Form.Lines = append(view.Form.Lines, render.OrderLine{})
	}
	for _, m := range domain.PaymentMethods {
		view.Methods = append(view.Methods, render.PaymentMethodOption{Key: m.Key, Label: m.Label, RefLabel: m.RefLabel})
	}

	acct, _ := AccountFrom(r.Context())
	view.CanDiscount, view.CanSetTax = acct.CanGiveDiscounts(), acct.CanChangeFinance()
	view.ExampleRate = exampleRate(r)
	view.Cashier = acct.User.FullName
	if view.Cashier == "" {
		view.Cashier = acct.User.Email
	}

	ws := workspaceID(r)
	if h.Customers == nil || h.Products == nil {
		view.Unavailable = true
	} else {
		if h.Orders != nil {
			tax, err := h.Orders.SaleTax(r.Context(), ws)
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				log.Println("❌ TaxRate error:", err)
				view.Unavailable = true
			}
			view.TaxRate, view.TaxInclusive, view.NoTaxReduces = tax.Rate, tax.Inclusive, tax.NoTaxReduces
			if view.CanSetTax && tax.Rate == 0 {
				// A failed look-up only leaves the question out: it must
				// never stop a sale.
				if view.AskTax, err = h.Orders.TaxAsked(r.Context(), ws); err != nil {
					log.Println("❌ TaxAsked error:", err)
				}
			}
		}
		customers, err := h.Customers.ListCustomers(r.Context(), ws)
		if err != nil {
			log.Println("❌ ListCustomers error:", err)
			view.Unavailable = true
		}
		for _, c := range customers {
			// Inactive customers can't get new orders; the walk-in customer
			// is offered on its own.
			if c.Status == domain.CustomerInactive || c.WalkIn {
				continue
			}
			name := services.CustomerName(c)
			var sub []string
			for _, s := range []string{c.Company, c.Email, c.PhoneNumber} {
				if s != "" && s != name {
					sub = append(sub, s)
				}
			}
			view.Customers = append(view.Customers, render.OrderOption{
				Level: c.PriceLevel,
				ID:    c.ID, Label: name, Name: name, Sub: strings.Join(sub, " · "),
				Search: strings.ToLower(strings.Join([]string{name, c.Company, c.Email, c.PhoneNumber}, " ")),
			})
		}
		newProductID, _ := strconv.Atoi(r.URL.Query().Get("product"))
		if err := h.loadSaleProducts(r, view, newProductID); err != nil {
			log.Println("❌ ListProducts error:", err)
			view.Unavailable = true
		}
		sort.SliceStable(view.Customers, func(i, j int) bool {
			return strings.ToLower(view.Customers[i].Name) < strings.ToLower(view.Customers[j].Name)
		})
	}

	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.RenderStatus(w, status, "addorder", data)
}

// loadSaleProducts fills in the products to sell: all of a small catalog, or
// the first page of a large one (#1391) with the products already on the
// form's lines, which must keep their product wherever it is in the catalog.
func (h *OrdersHandler) loadSaleProducts(r *http.Request, view *render.OrdersView, newProductID int) error {
	ctx, ws := r.Context(), workspaceID(r)
	products, found, err := h.Products.SearchProducts(ctx, ws, repository.ProductQuery{ForSale: true, Limit: services.SmallCatalog})
	if err != nil {
		return err
	}
	if found > services.SmallCatalog {
		view.Paged, view.ProductsFound = true, found
		products = products[:services.ProductPage]
		view.ProductsNext = nextOffset(0, len(products), found)

		ids := []int{newProductID}
		for _, l := range view.Form.Lines {
			ids = append(ids, l.ProductID)
		}
		chosen, _, err := h.Products.SearchProducts(ctx, ws, repository.ProductQuery{ForSale: true, IDs: ids})
		if err != nil {
			return err
		}
		view.LineProducts = map[int]*render.OrderOption{}
		for _, p := range chosen {
			o := saleOption(p)
			view.LineProducts[p.ID] = &o
			// A product just added is offered first, ready to tap.
			if p.ID == newProductID {
				products = append([]domain.Product{p}, slices.DeleteFunc(products, func(x domain.Product) bool { return x.ID == p.ID })...)
			}
		}
		if view.Categories, err = h.Products.ProductCategories(ctx, ws, true); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, p := range products {
		if p.ID == newProductID {
			view.NewProductID = p.ID
			view.ProductImageFailed = r.URL.Query().Get("error") == "image-type"
		}
		view.Products = append(view.Products, saleOption(p))
		if !view.Paged && p.Category != "" && !seen[p.Category] {
			seen[p.Category] = true
			view.Categories = append(view.Categories, p.Category)
		}
	}
	sort.Strings(view.Categories)
	return nil
}

// saleOption is a product as the sale page offers it.
func saleOption(p domain.Product) render.OrderOption {
	sell, codes, packNames := sellJSON(p)
	displayName := p.Name
	if p.Variant != "" && !strings.HasSuffix(strings.ToLower(p.Name), " "+strings.ToLower(p.Variant)) {
		displayName += " · " + p.Variant
	}
	return render.OrderOption{
		ID: p.ID, Label: displayName + " (" + p.SKU + ")", Price: p.Price, Stock: p.SellableStock(), MadeToOrder: p.MadeToOrder,
		Name: displayName, Sub: p.SKU, Category: p.Category, Thumb: productThumbURL(p),
		Search: strings.ToLower(strings.Join([]string{p.Name, p.SKU, p.Category, p.Brand, p.Family, p.Variant, p.PartNumber, codes}, " ")),
		Sell:   sell, Packs: packNames,
	}
}

// saleProducts answers GET /addorder/products with product tiles as HTML,
// for a catalog too large to send whole (#1391): a page of what ?q= and
// ?category= find from ?offset=, or the products in ?ids=3,7 (up to
// services.ProductPage of them) for lines already in a sale.
func (h *OrdersHandler) saleProducts(w http.ResponseWriter, r *http.Request) {
	if h.Products == nil {
		http.Error(w, "Products are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	query := repository.ProductQuery{ForSale: true, Text: q.Get("q"), Category: q.Get("category")}
	query.Offset, _ = strconv.Atoi(q.Get("offset"))
	query.Offset = max(query.Offset, 0)
	if q.Has("ids") {
		query = repository.ProductQuery{ForSale: true, IDs: []int{}}
		for _, s := range strings.Split(q.Get("ids"), ",") {
			id, err := strconv.Atoi(s)
			if err != nil || len(query.IDs) == services.ProductPage {
				http.Error(w, "Invalid product list.", http.StatusBadRequest)
				return
			}
			query.IDs = append(query.IDs, id)
		}
	}
	products, found, err := h.Products.SearchProducts(r.Context(), workspaceID(r), query)
	if err != nil {
		log.Println("❌ SearchProducts error:", err)
		http.Error(w, "The products could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	data := &render.RenderData{Account: accountFor(r)} // the business's currency (#1581)
	view := &data.Orders
	for _, p := range products {
		view.Products = append(view.Products, saleOption(p))
	}
	view.ProductsFound, view.ProductsNext = found, nextOffset(query.Offset, len(products), found)
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "sale_tiles", data)
}

// newFormToken is a random one-time key for an order form.
func newFormToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func orderRow(o domain.Order) render.OrderRow {
	row := render.OrderRow{
		ID:           o.ID,
		Code:         o.Code(),
		Customer:     o.CustomerName,
		Date:         o.OrderDate.Format("Jan 2, 2006"),
		Status:       o.Status,
		StatusLabel:  orderStatusLabel(o.Status),
		Online:       o.Channel == domain.OrderChannelOnlinePickup,
		Service:      o.Service,
		ServiceLabel: domain.OrderServiceDisplay(o.Channel, o.Service),
		Total:        o.Total,
		Notes:        o.Notes,
		Open:         o.Status == domain.OrderStatusOpen,

		Subtotal:      o.Subtotal,
		ItemDiscounts: o.ItemDiscounts(),
		Discount:      o.GivenDiscount(),
		TaxRemoved:    o.TaxRemoved,
		TaxRate:       o.TaxRate,
		Tax:           o.Tax,
		TaxName:       o.TaxName,
		TaxInclusive:  o.TaxInclusive,
	}
	row.Breakdown = row.ItemDiscounts > 0 || row.Discount > 0 || row.TaxRemoved > 0 || (row.Tax > 0 && !row.TaxInclusive)
	row.TaxAdded, row.TaxNotes = o.TaxLines()
	row.Breakdown = row.Breakdown || o.HasTaxCategories()
	if o.InvoiceID != 0 {
		row.InvoiceID = o.InvoiceID
		row.InvoiceCode = domain.Invoice{Number: o.InvoiceNumber}.Code()
		row.InvoiceVoid = o.InvoiceVoid
	}
	for _, it := range o.Items {
		row.ItemCount += it.Quantity
		row.Items = append(row.Items, render.OrderItemRow{
			ProductID: it.ProductID, SKU: it.SKU, Name: it.Name, Quantity: it.Quantity, UnitPrice: it.UnitPrice, Discount: it.Discount, LineTotal: it.LineTotal, Note: it.PriceNote,
		})
	}
	return row
}

// sellJSON describes how a product can be sold, for the sale page's
// script: cents for prices so the page prices exactly as the server does.
//
//	{"p":1299,"w":1050,"t":[[10,1150]],"c":["0490…"],
//	 "x":{"k":"taxable","r":5000},
//	 "k":[{"id":4,"n":"Case of 24","u":24,"p":2800,"w":null,"t":[],"c":["…"],"s":"COLA-24"}]}
//
// x is there only for a product in a tax category (#1536): its kind, and its
// rate in thousandths of a percent.
//
// It also returns the codes (for search) and the active packs' names.
func sellJSON(p domain.Product) (string, string, string) {
	type tier [2]int64
	tiers := func(ts []domain.PriceTier) []tier {
		out := []tier{}
		for _, t := range ts {
			out = append(out, tier{int64(t.MinQty), domain.Cents(t.Price)})
		}
		return out
	}
	cents := func(v *float64) *int64 {
		if v == nil {
			return nil
		}
		c := domain.Cents(*v)
		return &c
	}
	type pack struct {
		ID    int      `json:"id"`
		Name  string   `json:"n"`
		Units int      `json:"u"`
		Price int64    `json:"p"`
		W     *int64   `json:"w"`
		Tiers []tier   `json:"t"`
		Codes []string `json:"c"`
		SKU   string   `json:"s"`
	}
	type lineTax struct {
		Kind  string `json:"k"`
		Milli int64  `json:"r"`
	}
	out := struct {
		Price int64    `json:"p"`
		W     *int64   `json:"w"`
		Tiers []tier   `json:"t"`
		Codes []string `json:"c"`
		Tax   *lineTax `json:"x,omitempty"`
		Packs []pack   `json:"k"`
	}{Price: domain.Cents(p.Price), W: cents(p.WholesalePrice), Tiers: tiers(p.Tiers), Codes: append([]string{}, p.Barcodes...), Packs: []pack{}}
	if p.Tax != nil {
		out.Tax = &lineTax{Kind: p.Tax.Kind, Milli: int64(math.Round(p.Tax.Rate * 1000))}
	}
	codes := append([]string{}, p.Barcodes...)
	var names []string
	for _, pk := range p.Packs {
		if !pk.Active {
			continue
		}
		out.Packs = append(out.Packs, pack{ID: pk.ID, Name: pk.Name, Units: pk.Units, Price: domain.Cents(pk.Price),
			W: cents(pk.WholesalePrice), Tiers: tiers(pk.Tiers), Codes: append([]string{}, pk.Barcodes...), SKU: pk.SKU})
		codes = append(codes, pk.Barcodes...)
		if pk.SKU != "" {
			codes = append(codes, pk.SKU)
		}
		names = append(names, pk.Name)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "{}", "", ""
	}
	return string(b), strings.Join(codes, " "), strings.Join(names, " · ")
}

// businessTax is how the signed-in business names its tax (#1339).
func businessTax(r *http.Request) currency.Tax {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return acct.Workspace.Tax()
	}
	return currency.TaxFor("", "", "")
}

// exampleRate is the rate shown as an example of what to type.
func exampleRate(r *http.Request) string {
	if s := businessTax(r).SuggestedRate; s > 0 {
		return domain.FormatRate(s)
	}
	return "8.25"
}
