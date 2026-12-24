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
	moneyfmt "aumkeeper/internal/money"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PurchasingHandler serves suppliers, purchase orders, receiving, supplier
// bills and supplier payments for owners and admins (#538). It is a thin
// layer over internal/repository/purchase_orders.go, which keeps stock,
// cost, receipts and the books in step:
//
//	GET  /purchasing                         reorder list, orders, suppliers
//	POST /purchasing/suppliers               add a supplier
//	POST /purchasing/suppliers/{id}/archive  archive a supplier
//	POST /purchasing/orders                  new draft order (lines, or from the reorder list)
//	GET  /purchasing/orders/{id}             one order
//	POST /purchasing/orders/{id}             action=approve|send|cancel|receive|bill|pay
type PurchasingHandler struct {
	Renderer *render.Renderer
	Pool     *pgxpool.Pool
	Location *time.Location
}

// PurchasingPath is the purchasing overview.
const PurchasingPath = "/purchasing"

func NewPurchasingHandler(r *render.Renderer, pool *pgxpool.Pool, loc *time.Location) *PurchasingHandler {
	return &PurchasingHandler{Renderer: r, Pool: pool, Location: loc}
}

// Register adds the purchasing routes, each wrapped (sign-in) by wrap.
func (h *PurchasingHandler) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	for _, p := range []string{
		"GET " + PurchasingPath,
		"POST " + PurchasingPath + "/suppliers",
		"POST " + PurchasingPath + "/suppliers/{id}/archive",
		"POST " + PurchasingPath + "/orders",
		"GET " + PurchasingPath + "/orders/{id}",
		"POST " + PurchasingPath + "/orders/{id}",
	} {
		mux.Handle(p, wrap(h))
	}
}

var purchasingNotices = map[string]string{
	"supplier":    "Supplier added.",
	"archived":    "Supplier archived. Its orders and bills are kept.",
	"created":     "Draft order saved. Nothing is on order until you approve it, and stock changes only when you receive a delivery.",
	"approved":    "Order approved. Its units now count as on order, so the reorder list won't suggest them again.",
	"sent":        "Order marked as sent to the supplier.",
	"cancelled":   "Order cancelled. Anything already received stays in stock.",
	"received":    "Delivery received. Stock, cost and the product's history are updated.",
	"receivedDup": "That delivery was already received, so nothing changed.",
	"billed":      "Supplier bill recorded. It is in your books as owed to the supplier.",
	"billedDup":   "That bill was already recorded, so nothing changed.",
	"paid":        "Payment recorded against the bill.",
	"paidDup":     "That payment was already recorded, so nothing changed.",
}

var poStatusLabel = map[string]string{
	repository.POStatusDraft:          "Draft",
	repository.POStatusApproved:       "Approved",
	repository.POStatusSent:           "Sent",
	repository.POStatusPartlyReceived: "Partly received",
	repository.POStatusReceived:       "Received",
	repository.POStatusCancelled:      "Cancelled",
}

func (h *PurchasingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !acct.CanManageTeam() {
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
		return
	}
	if h.Pool == nil {
		http.Error(w, "Purchasing is unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	switch {
	case path == PurchasingPath && r.Method == http.MethodGet:
		h.overview(w, r, http.StatusOK, "")
	case path == PurchasingPath+"/suppliers" && r.Method == http.MethodPost:
		h.createSupplier(w, r, acct)
	case strings.HasSuffix(path, "/archive") && r.Method == http.MethodPost && id > 0:
		h.archiveSupplier(w, r, acct, id)
	case path == PurchasingPath+"/orders" && r.Method == http.MethodPost:
		h.createOrder(w, r, acct)
	case id > 0 && r.Method == http.MethodGet:
		h.order(w, r, id, http.StatusOK, "", nil)
	case id > 0 && r.Method == http.MethodPost:
		h.act(w, r, acct, id)
	default:
		http.NotFound(w, r)
	}
}

// dollars formats cents as "$1,234.56", with a minus sign when negative.
func poDollars(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "−", -c
	}
	whole := strconv.FormatInt(c/100, 10)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return fmt.Sprintf("%s$%s.%02d", sign, whole, c%100)
}

// parseCents reads a dollar amount typed in a form.
func poParseCents(s string) (int64, bool) {
	c, err := moneyfmt.Parse(strings.ReplaceAll(s, ",", ""))
	return int64(c), err == nil
}

// formKey is the form's one-time key, or "" if it is not one.
func poFormKey(r *http.Request) string {
	k := strings.TrimSpace(r.PostFormValue("token"))
	if len(k) < 16 || len(k) > 40 {
		return ""
	}
	return k
}

func (h *PurchasingHandler) render(w http.ResponseWriter, r *http.Request, status int, title string, v render.PurchasingView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "purchasing", &render.RenderData{
		Account: accountFor(r), Title: title, Description: "Suppliers, purchase orders, deliveries and supplier bills",
		Page: "products", Purchasing: v,
	})
}

func (h *PurchasingHandler) overview(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	ctx, ws := r.Context(), workspaceID(r)
	loc := config.BusinessLocation(ctx, h.Location)
	v := render.PurchasingView{Error: errMsg, Notice: purchasingNotices[r.URL.Query().Get("done")], Token: newFormToken(),
		LineSlots: []int{1, 2, 3, 4, 5}}
	fail := func(what string, err error) {
		log.Printf("❌ Purchasing %s: %v", what, err)
		v.Error = "Purchasing is unavailable right now. Please try again."
		status = http.StatusInternalServerError
	}
	suggestions, err := repository.ReorderSuggestions(ctx, h.Pool, ws)
	if err != nil {
		fail("reorder list", err)
	}
	for _, s := range suggestions {
		v.Reorder = append(v.Reorder, render.ReorderRow{ProductID: s.ProductID, Name: s.Name, SKU: s.SKU, Stock: s.Stock,
			Level: s.Level, OnOrder: s.OnOrder, Units: s.Units, UnitCost: plainCents(s.UnitCostCents)})
	}
	orders, err := repository.ListPurchaseOrders(ctx, h.Pool, ws, 0, 50)
	if err != nil {
		fail("orders", err)
	}
	for _, o := range orders {
		v.Orders = append(v.Orders, render.PurchaseOrderRow{ID: o.ID, Label: o.Label(), Supplier: o.SupplierName,
			Status: poStatusLabel[o.Status], StatusClass: o.Status, Total: poDollars(o.OrderedCents()),
			Outstanding: o.OutstandingUnits(), Created: o.CreatedAt.In(loc).Format("Jan 2, 2006")})
	}
	suppliers, err := repository.ListSuppliers(ctx, h.Pool, ws, false)
	if err != nil {
		fail("suppliers", err)
	}
	for _, s := range suppliers {
		row := render.SupplierRow{ID: s.ID, Name: s.Name, Terms: s.Terms}
		if b, err := repository.SupplierBalanceFor(ctx, h.Pool, ws, s.ID); err != nil {
			fail("supplier balance", err)
		} else {
			row.OnOrder, row.Unbilled, row.Owed = poDollars(b.OnOrderCents), poDollars(b.UnbilledReceivedCents), poDollars(b.OwedCents)
			row.OwesSomething = b.OwedCents > 0
		}
		v.Suppliers = append(v.Suppliers, row)
	}
	products, err := repository.PurchasableProducts(ctx, h.Pool, ws)
	if err != nil {
		fail("products", err)
	}
	if len(products) > repository.MaxPurchasable {
		// Too many to choose from in a list, so each line takes a code. What
		// was typed comes back after an error.
		v.ByCode = true
		codes, units, costs := r.PostForm["code"], r.PostForm["units"], r.PostForm["cost"]
		for n := range v.LineSlots {
			at := func(list []string) string {
				if n < len(list) {
					return list[n]
				}
				return ""
			}
			v.CodeLines = append(v.CodeLines, render.PurchaseCodeLine{Code: at(codes), Units: at(units), Cost: at(costs)})
		}
		products = nil
	}
	for _, p := range products {
		v.Products = append(v.Products, render.PurchaseProductOption{ID: p.ID,
			Label: fmt.Sprintf("%s (%s) · %d on hand", p.Name, p.SKU, p.Stock), UnitCost: plainCents(p.CostCents)})
	}
	h.render(w, r, status, "Purchasing", v)
}

func (h *PurchasingHandler) createSupplier(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	lead, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("leadDays")))
	if strings.TrimSpace(r.PostFormValue("leadDays")) == "" {
		lead, err = 0, nil
	}
	if err != nil {
		h.overview(w, r, http.StatusBadRequest, "Enter the supplier's lead time as a whole number of days, or leave it blank.")
		return
	}
	_, err = repository.CreateSupplier(r.Context(), h.Pool, workspaceID(r), repository.SupplierInput{
		Name: r.PostFormValue("name"), ContactName: r.PostFormValue("contact"), Email: r.PostFormValue("email"),
		Phone: r.PostFormValue("phone"), Terms: r.PostFormValue("terms"), LeadTimeDays: lead, Notes: r.PostFormValue("notes"),
	}, acct.User)
	switch {
	case errors.Is(err, repository.ErrSupplierName):
		h.overview(w, r, http.StatusBadRequest, "Give the supplier a name.")
	case errors.Is(err, repository.ErrSupplierExists):
		h.overview(w, r, http.StatusConflict, "You already have a supplier with that name.")
	case errors.Is(err, repository.ErrSupplierText):
		h.overview(w, r, http.StatusBadRequest, "One of the supplier's details is too long, or the lead time is over 365 days.")
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing supplier:", err)
		h.overview(w, r, http.StatusInternalServerError, "The supplier could not be saved. Please try again.")
	default:
		http.Redirect(w, r, PurchasingPath+"?done=supplier", http.StatusSeeOther)
	}
}

func (h *PurchasingHandler) archiveSupplier(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64) {
	err := repository.ArchiveSupplier(r.Context(), h.Pool, workspaceID(r), id, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing archive supplier:", err)
		h.overview(w, r, http.StatusInternalServerError, "The supplier could not be archived. Please try again.")
	default:
		http.Redirect(w, r, PurchasingPath+"?done=archived", http.StatusSeeOther)
	}
}

// createOrder saves a draft: from ticked reorder rows (action=reorder) or
// from typed lines (product, units and unit cost, in matching order).
func (h *PurchasingHandler) createOrder(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	ctx, ws := r.Context(), workspaceID(r)
	supplierID, _ := strconv.ParseInt(r.PostFormValue("supplier"), 10, 64)
	if supplierID <= 0 {
		h.overview(w, r, http.StatusBadRequest, "Choose the supplier for this order.")
		return
	}
	key := poFormKey(r)
	var o repository.PurchaseOrder
	var err error
	if r.PostFormValue("action") == "reorder" {
		var ids []int
		for _, s := range r.PostForm["pick"] {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				ids = append(ids, n)
			}
		}
		if len(ids) == 0 {
			h.overview(w, r, http.StatusBadRequest, "Tick the products to order from the reorder list.")
			return
		}
		o, err = repository.CreateDraftFromReorder(ctx, h.Pool, ws, supplierID, ids, key, acct.User)
	} else {
		products, units, costs := r.PostForm["product"], r.PostForm["units"], r.PostForm["cost"]
		if codes := r.PostForm["code"]; len(codes) > 0 {
			var problem string
			if products, problem, err = h.productsByCode(ctx, ws, codes); err != nil {
				log.Println("❌ Purchasing codes:", err)
				h.overview(w, r, http.StatusInternalServerError, "The order could not be saved. Please try again.")
				return
			}
			if problem != "" {
				h.overview(w, r, http.StatusBadRequest, problem)
				return
			}
		}
		var lines []repository.POLineInput
		for i, ps := range products {
			if strings.TrimSpace(ps) == "" {
				continue // an unused row
			}
			pid, err1 := strconv.Atoi(ps)
			var u string
			var c string
			if i < len(units) {
				u = units[i]
			}
			if i < len(costs) {
				c = costs[i]
			}
			n, err2 := strconv.Atoi(strings.TrimSpace(u))
			cents, okCost := poParseCents(c)
			if err1 != nil || err2 != nil || n <= 0 || !okCost {
				h.overview(w, r, http.StatusBadRequest, "For each product, enter whole units above zero and a unit cost such as 3.00.")
				return
			}
			lines = append(lines, repository.POLineInput{ProductID: pid, Units: n, UnitCostCents: cents})
		}
		if len(lines) == 0 {
			h.overview(w, r, http.StatusBadRequest, "Add at least one product to the order.")
			return
		}
		o, err = repository.CreatePurchaseOrder(ctx, h.Pool, ws, repository.PurchaseOrderInput{
			SupplierID: supplierID, Lines: lines, Note: r.PostFormValue("note"), Key: key,
		}, acct.User)
	}
	switch {
	case errors.Is(err, repository.ErrNoReorder):
		h.overview(w, r, http.StatusConflict, "Those products no longer need reordering. The list below is up to date.")
	case errors.Is(err, repository.ErrPOLines):
		h.overview(w, r, http.StatusBadRequest, "Each product can be on the order once, with whole units above zero and a cost in range.")
	case errors.Is(err, repository.ErrPOProduct):
		h.overview(w, r, http.StatusBadRequest, "One of those products is not an active product in your catalog.")
	case errors.Is(err, repository.ErrSupplierArchived), errors.Is(err, repository.ErrNotFound):
		h.overview(w, r, http.StatusBadRequest, "Choose one of your current suppliers.")
	case errors.Is(err, repository.ErrPOText):
		h.overview(w, r, http.StatusBadRequest, "The note is too long. Keep it under 500 characters.")
	case errors.Is(err, repository.ErrPOKey):
		h.overview(w, r, http.StatusBadRequest, "This form expired. Please enter the order again.")
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing create order:", err)
		h.overview(w, r, http.StatusInternalServerError, "The order could not be saved. Please try again.")
	default:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=created", PurchasingPath, o.ID), http.StatusSeeOther)
	}
}

// productsByCode turns typed SKUs and barcodes into product IDs, blank lines
// staying blank. problem says which code can't be used.
func (h *PurchasingHandler) productsByCode(ctx context.Context, ws int, codes []string) (ids []string, problem string, err error) {
	for _, c := range codes[:min(len(codes), 100)] {
		c = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(c, "\x00", ""), ""))
		if c == "" {
			ids = append(ids, "")
			continue
		}
		id, pack, err := repository.ProductByCode(ctx, h.Pool, ws, c)
		c, _ = cutText(c, 64)
		switch {
		case errors.Is(err, repository.ErrNotFound):
			return nil, fmt.Sprintf("No product has the SKU or barcode %s. Check it on the Products page.", c), nil
		case err != nil:
			return nil, "", err
		case pack:
			return nil, fmt.Sprintf("%s is the code of a pack. Enter the code of a single one, and how many single units to order.", c), nil
		}
		ids = append(ids, strconv.Itoa(id))
	}
	return ids, "", nil
}

// order shows one order. entered carries typed delivery units back after
// an error.
func (h *PurchasingHandler) order(w http.ResponseWriter, r *http.Request, id int64, status int, errMsg string, entered map[int64]string) {
	ctx, ws := r.Context(), workspaceID(r)
	loc := config.BusinessLocation(ctx, h.Location)
	o, err := repository.GetPurchaseOrder(ctx, h.Pool, ws, id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	var rec repository.POReconciliation
	var bills []repository.OrderBill
	var accounts []repository.PayAccount
	if err == nil {
		rec, err = repository.ReconcilePurchaseOrder(ctx, h.Pool, ws, id)
	}
	if err == nil {
		bills, err = repository.OrderBills(ctx, h.Pool, ws, id)
	}
	if err == nil && len(bills) > 0 {
		accounts, err = repository.PayAccounts(ctx, h.Pool, ws)
	}
	if err != nil {
		log.Println("❌ Purchasing order:", err)
		http.Error(w, "This order is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	d := &render.PurchaseOrderDetail{ID: o.ID, Label: o.Label(), Supplier: o.SupplierName, Status: poStatusLabel[o.Status],
		StatusClass: o.Status, Note: o.Note, Created: o.CreatedAt.In(loc).Format("Mon, Jan 2, 2006"),
		Total: poDollars(o.OrderedCents()), Outstanding: o.OutstandingUnits(),
		Received: poDollars(rec.ReceivedCents), Billed: poDollars(rec.BilledCents), Unbilled: poDollars(rec.UnbilledCents),
		BilledAhead: rec.UnbilledCents < 0}
	switch o.Status {
	case repository.POStatusDraft:
		d.CanApprove, d.CanCancel = true, true
	case repository.POStatusApproved:
		d.CanSend, d.CanCancel, d.CanReceive = true, true, true
	case repository.POStatusSent, repository.POStatusPartlyReceived:
		d.CanCancel, d.CanReceive = true, true
	}
	d.CanReceive = d.CanReceive && o.OutstandingUnits() > 0
	d.CanBill = o.Status != repository.POStatusDraft && !(o.Status == repository.POStatusCancelled && rec.ReceivedCents == 0)
	if rec.UnbilledCents > 0 {
		d.SuggestedBill = plainCents(rec.UnbilledCents)
	}
	for _, l := range o.Lines {
		d.Lines = append(d.Lines, render.PurchaseLineRow{LineID: l.ID, Name: l.Name, SKU: l.SKU, Ordered: l.OrderedUnits,
			Received: l.ReceivedUnits, Cancelled: l.CancelledUnits, Outstanding: l.Outstanding(),
			UnitCost: poDollars(l.UnitCostCents), Entered: entered[l.ID]})
	}
	for _, b := range bills {
		row := render.PurchaseBillRow{ID: b.ID, InvoiceRef: b.InvoiceRef, BilledOn: b.BilledOn.Format("Jan 2, 2006"),
			Amount: poDollars(b.Cents), Paid: poDollars(b.PaidCents + b.CreditCents), Owed: poDollars(b.OwedCents),
			OwedValue: plainCents(b.OwedCents), Open: b.OwedCents > 0}
		if b.AheadCents > 0 {
			row.Ahead = poDollars(b.AheadCents)
		}
		d.Bills = append(d.Bills, row)
	}
	for _, a := range accounts {
		d.PayAccounts = append(d.PayAccounts, render.PayAccountOption{ID: a.ID, Name: a.Name})
	}
	v := render.PurchasingView{Order: d, Error: errMsg, Notice: purchasingNotices[r.URL.Query().Get("done")], Token: newFormToken()}
	h.render(w, r, status, o.Label(), v)
}

func (h *PurchasingHandler) act(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64) {
	ctx, ws := r.Context(), workspaceID(r)
	back := func(done string) {
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=%s", PurchasingPath, id, done), http.StatusSeeOther)
	}
	fail := func(code int, msg string) { h.order(w, r, id, code, msg, nil) }
	var err error
	switch r.PostFormValue("action") {
	case "approve":
		_, err = repository.ApprovePurchaseOrder(ctx, h.Pool, ws, id, acct.User)
		if err == nil {
			back("approved")
			return
		}
	case "send":
		_, err = repository.SendPurchaseOrder(ctx, h.Pool, ws, id, acct.User)
		if err == nil {
			back("sent")
			return
		}
	case "cancel":
		_, err = repository.CancelPurchaseOrder(ctx, h.Pool, ws, id, acct.User)
		if err == nil {
			back("cancelled")
			return
		}
	case "receive":
		h.receive(w, r, acct, id)
		return
	case "bill":
		h.bill(w, r, acct, id)
		return
	case "pay":
		h.pay(w, r, acct, id)
		return
	default:
		fail(http.StatusBadRequest, "Choose what to do with this order.")
		return
	}
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case errors.Is(err, repository.ErrPOState):
		fail(http.StatusConflict, "The order has moved on since this page loaded, so that step no longer applies. Its current state is below.")
	default:
		log.Println("❌ Purchasing order action:", err)
		fail(http.StatusInternalServerError, "That step could not be saved. Please try again.")
	}
}

func (h *PurchasingHandler) receive(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64) {
	var lines []repository.POReceiveLine
	entered := map[int64]string{}
	for k, vals := range r.PostForm {
		ls, ok := strings.CutPrefix(k, "recv-")
		if !ok || len(vals) == 0 {
			continue
		}
		lineID, err := strconv.ParseInt(ls, 10, 64)
		if err != nil {
			continue
		}
		entered[lineID] = vals[0]
	}
	for lineID, typed := range entered {
		typed = strings.TrimSpace(typed)
		if typed == "" || typed == "0" {
			continue // nothing of this line arrived
		}
		n, err := strconv.Atoi(typed)
		if err != nil || n < 0 {
			h.order(w, r, id, http.StatusBadRequest, "Enter the units that arrived as whole numbers. Leave a line blank if none came.", entered)
			return
		}
		lines = append(lines, repository.POReceiveLine{LineID: lineID, Units: n})
	}
	if len(lines) == 0 {
		h.order(w, r, id, http.StatusBadRequest, "Enter how many units arrived for at least one line.", entered)
		return
	}
	res, err := repository.ReceivePurchaseOrder(r.Context(), h.Pool, workspaceID(r), id, repository.POReceiveInput{
		Lines: lines, VendorRef: r.PostFormValue("vendorRef"), Key: poFormKey(r),
	}, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrOverReceipt):
		h.order(w, r, id, http.StatusConflict, "That is more than is still expected on a line, so nothing was received. If the supplier sent extra, receive what was ordered and add the rest on the product page.", entered)
	case errors.Is(err, repository.ErrPOState):
		h.order(w, r, id, http.StatusConflict, "This order can't take deliveries now. Approve it first, or it is already closed.", nil)
	case errors.Is(err, repository.ErrPOReceiveLine):
		h.order(w, r, id, http.StatusBadRequest, "One of those lines is not on this order. Refresh the page and try again.", nil)
	case errors.Is(err, repository.ErrPOKey), errors.Is(err, repository.ErrPOText):
		h.order(w, r, id, http.StatusBadRequest, "This form expired or the delivery reference is too long. Please enter the delivery again.", entered)
	case errors.Is(err, repository.ErrNotMember), errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing receive:", err)
		h.order(w, r, id, http.StatusInternalServerError, "The delivery could not be saved. Please try again.", entered)
	case res.Duplicate:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=receivedDup", PurchasingPath, id), http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=received", PurchasingPath, id), http.StatusSeeOther)
	}
}

// today is the business's calendar date, for dating a bill or payment.
func (h *PurchasingHandler) today(r *http.Request) time.Time {
	return config.BusinessDate(time.Now(), config.BusinessLocation(r.Context(), h.Location))
}

func (h *PurchasingHandler) bill(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64) {
	cents, ok := poParseCents(r.PostFormValue("amount"))
	if !ok || cents <= 0 {
		h.order(w, r, id, http.StatusBadRequest, "Enter the bill's total, such as 30.00.", nil)
		return
	}
	b, err := repository.RecordSupplierBill(r.Context(), h.Pool, workspaceID(r), id, repository.POBillInput{
		Cents: cents, InvoiceRef: r.PostFormValue("invoice"), Key: poFormKey(r),
		AcceptAhead: r.PostFormValue("ahead") == "yes", AheadReason: r.PostFormValue("aheadReason"),
		On: h.today(r),
	}, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrBillExceedsReceived):
		h.order(w, r, id, http.StatusConflict, "This bill is for more than has arrived on the order, so it wasn't recorded. Check the amount, or tick that the supplier billed before delivering and say why.", nil)
	case errors.Is(err, repository.ErrBillAheadReason):
		h.order(w, r, id, http.StatusBadRequest, "Say why the bill is ahead of the delivery.", nil)
	case errors.Is(err, repository.ErrSupplierInvoiceUsed):
		h.order(w, r, id, http.StatusConflict, "That supplier invoice number is already recorded, so it wasn't recorded again.", nil)
	case errors.Is(err, repository.ErrBillPeriodClosed):
		h.order(w, r, id, http.StatusConflict, "Your books are closed for today's date, so the bill can't be recorded. Reopen the period first.", nil)
	case errors.Is(err, repository.ErrBillKeyUsed), errors.Is(err, repository.ErrPOKey), errors.Is(err, repository.ErrPOText):
		h.order(w, r, id, http.StatusBadRequest, "This form expired or the invoice number is too long. Please enter the bill again.", nil)
	case errors.Is(err, repository.ErrBillAmount):
		h.order(w, r, id, http.StatusBadRequest, "Enter the bill's total, such as 30.00.", nil)
	case errors.Is(err, repository.ErrPOState):
		h.order(w, r, id, http.StatusConflict, "Approve the order before recording its bill.", nil)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing bill:", err)
		h.order(w, r, id, http.StatusInternalServerError, "The bill could not be saved. Please try again.", nil)
	case b.Duplicate:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=billedDup", PurchasingPath, id), http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=billed", PurchasingPath, id), http.StatusSeeOther)
	}
}

func (h *PurchasingHandler) pay(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64) {
	cents, ok := poParseCents(r.PostFormValue("amount"))
	if !ok || cents <= 0 {
		h.order(w, r, id, http.StatusBadRequest, "Enter the amount paid, such as 20.00.", nil)
		return
	}
	billID, _ := strconv.ParseInt(r.PostFormValue("bill"), 10, 64)
	accountID, _ := strconv.ParseInt(r.PostFormValue("account"), 10, 64)
	res, err := repository.PaySupplierBill(r.Context(), h.Pool, workspaceID(r), id, repository.SupplierPayInput{
		BillID: billID, Cents: cents, AccountID: accountID, Key: poFormKey(r),
	}, acct.User)
	switch {
	case errors.Is(err, repository.ErrBillNotOnPurchase):
		h.order(w, r, id, http.StatusBadRequest, "Choose one of this order's bills to pay.", nil)
	case errors.Is(err, repository.ErrPayAccount):
		h.order(w, r, id, http.StatusBadRequest, "Choose the account you paid from.", nil)
	case errors.Is(err, repository.ErrPayMoreThanOwed):
		h.order(w, r, id, http.StatusConflict, "That is more than is still owed on the bill, so nothing was recorded.", nil)
	case errors.Is(err, repository.ErrPayPeriodClosed):
		h.order(w, r, id, http.StatusConflict, "Your books are closed for today's date, so the payment can't be recorded. Reopen the period first.", nil)
	case errors.Is(err, repository.ErrPayKeyUsed):
		// Never ask to enter it again: the first one was recorded.
		h.order(w, r, id, http.StatusConflict, "This form already recorded a different payment. Look at what is still owed on this order before you enter another.", nil)
	case errors.Is(err, repository.ErrPOKey):
		h.order(w, r, id, http.StatusBadRequest, "This form expired. Please enter the payment again.", nil)
	case errors.Is(err, repository.ErrPayAmount):
		h.order(w, r, id, http.StatusBadRequest, "Enter the amount paid, such as 20.00.", nil)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing pay:", err)
		h.order(w, r, id, http.StatusInternalServerError, "The payment could not be saved. Please try again.", nil)
	case res.Duplicate:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=paidDup", PurchasingPath, id), http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=paid", PurchasingPath, id), http.StatusSeeOther)
	}
}
