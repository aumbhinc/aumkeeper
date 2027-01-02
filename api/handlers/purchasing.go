package handlers

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	moneyfmt "aumkeeper/internal/money"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PurchasingHandler serves suppliers, purchase orders, receiving, supplier
// bills and supplier payments for owners and admins (#538), and shows them
// to an accountant (#1537). It is a thin
// layer over internal/repository/purchase_orders.go, which keeps stock,
// cost, receipts and the books in step:
//
//	GET  /purchasing                         reorder list, orders, suppliers
//	GET  /purchasing/suppliers               every supplier: search, filter, sort (#1731)
//	POST /purchasing/suppliers               add a supplier
//	GET  /purchasing/suppliers/{id}          one supplier (#1731)
//	POST /purchasing/suppliers/{id}          action=save|restore|contact-add|contact-save|contact-remove
//	POST /purchasing/suppliers/{id}/archive  archive a supplier
//	POST /purchasing/orders                  new draft order (lines, or from the reorder list)
//	GET  /purchasing/orders/{id}             one order
//	POST /purchasing/orders/{id}             action=approve|send|cancel|receive|bill|pay
type PurchasingHandler struct {
	Renderer *render.Renderer
	Pool     *pgxpool.Pool
	Location *time.Location
	// Assistant is true when Aum is running, so the overview may offer
	// "Scan an invoice" (the Invoice photo button lives on the dashboard).
	Assistant bool
}

// PurchasingPath is the purchasing overview.
const PurchasingPath = "/purchasing"

func NewPurchasingHandler(r *render.Renderer, pool *pgxpool.Pool, loc *time.Location) *PurchasingHandler {
	return &PurchasingHandler{Renderer: r, Pool: pool, Location: loc}
}

// Router is where handlers register their routes: http.ServeMux, or the app's
// own around it.
type Router interface {
	Handle(pattern string, h http.Handler)
}

// Register adds the purchasing routes, each wrapped (sign-in) by wrap.
func (h *PurchasingHandler) Register(mux Router, wrap func(http.Handler) http.Handler) {
	for _, p := range []string{
		"GET " + PurchasingPath,
		"GET " + PurchasingPath + "/suppliers",
		"POST " + PurchasingPath + "/suppliers",
		"GET " + PurchasingPath + "/suppliers/{id}",
		"POST " + PurchasingPath + "/suppliers/{id}",
		"POST " + PurchasingPath + "/suppliers/{id}/archive",
		"POST " + PurchasingPath + "/orders",
		"GET " + PurchasingPath + "/orders/{id}",
		"POST " + PurchasingPath + "/orders/{id}",
	} {
		mux.Handle(p, wrap(h))
	}
}

var purchasingNotices = map[string]string{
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
	if !ok || acct.Workspace == nil || !mayUseBooks(r, acct) {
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
	case path == PurchasingPath+"/suppliers" && r.Method != http.MethodPost:
		h.supplierList(w, r)
	case path == PurchasingPath+"/suppliers" && r.Method == http.MethodPost:
		h.createSupplier(w, r, acct)
	case strings.HasSuffix(path, "/archive") && r.Method == http.MethodPost && id > 0:
		h.archiveSupplier(w, r, acct, id)
	case strings.HasPrefix(path, PurchasingPath+"/suppliers/") && id > 0 && r.Method == http.MethodPost:
		h.changeSupplier(w, r, acct, id)
	case strings.HasPrefix(path, PurchasingPath+"/suppliers/") && id > 0:
		h.supplierPage(w, r, id, http.StatusOK, supplierProblem{})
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

// The reorder list and the new order form make orders under keys of their
// own, so a key one of them used never answers for the other: the reorder
// list's all start with reorderPrefix, a new order's never do.
const reorderPrefix = "ro-"

func newReorderToken() string { return reorderPrefix + newFormToken() }

// newOrderKey is the new order form's one-time key, or "" if it is not one.
func newOrderKey(r *http.Request) string {
	k := poFormKey(r)
	if strings.HasPrefix(k, reorderPrefix) {
		return ""
	}
	return k
}

// reorderKey is the key a reorder is saved under, or "" if it has none. A
// page opened before the reorder list had its own keys sends one without the
// prefix, which both of its forms have: that is shared, otherwise "".
func reorderKey(r *http.Request) (key, shared string) {
	k := poFormKey(r)
	if k == "" || strings.HasPrefix(k, reorderPrefix) {
		return k, ""
	}
	return reorderPrefix + k, k
}

func (h *PurchasingHandler) render(w http.ResponseWriter, r *http.Request, status int, title string, v render.PurchasingView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "purchasing", &render.RenderData{
		Account: accountFor(r), Title: title, Description: "Suppliers, purchase orders, deliveries and supplier bills",
		Page: "products", Purchasing: v,
	})
}

func (h *PurchasingHandler) overview(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	h.overviewFor(w, r, status, overviewMessage{text: errMsg})
}

// overviewMessage is what the overview has to say about a form it refused.
type overviewMessage struct {
	text  string
	about repository.PurchaseOrder // linked beside text, if any
	// newKey gives the refused order form a new key. The owner must then have
	// read why, so it only counts when text is really shown.
	newKey bool
}

// overviewFor is the overview with a message. A form that comes back carries
// its key exactly as it was sent, so sending it again makes every check
// again, unless the page shows a message that says why the key is new.
func (h *PurchasingHandler) overviewFor(w http.ResponseWriter, r *http.Request, status int, msg overviewMessage) {
	cur := businessCurrency(r)
	ctx, ws := r.Context(), workspaceID(r)
	loc := config.BusinessLocation(ctx, h.Location)
	v := render.PurchasingView{Error: msg.text, Notice: cmp.Or(listNotice(r, services.ListSuppliers), purchasingNotices[r.URL.Query().Get("done")]), Token: newFormToken(), ReorderToken: newReorderToken(),
		NewOrder: render.PurchaseOrderForm{Lines: make([]render.PurchaseOrderFormLine, orderFormLines)}}
	if msg.about.ID != 0 {
		v.ErrorOrderID, v.ErrorOrder = msg.about.ID, msg.about.Label()
	}
	if acct, ok := AccountFrom(ctx); ok {
		// The rule the dashboard uses to show Aum's bar (#570), with the plan
		// and role checks the invoice photo route makes.
		v.ScanInvoice = h.Assistant && !acct.IsStore() && acct.AllowsAum() && acct.CanManageTeam()
	}
	if r.Method == http.MethodPost && r.URL.Path == PurchasingPath+"/suppliers" {
		in, _ := supplierInput(r)
		v.NewSupplier = &render.SupplierForm{Name: in.Name, Kind: in.Kind, Contact: in.ContactName, Email: in.Email,
			Phone: in.Phone, Terms: in.Terms, LeadDays: r.PostFormValue("leadDays")}
	}
	orderForm := r.Method == http.MethodPost && r.URL.Path == PurchasingPath+"/orders"
	reorder := orderForm && r.PostFormValue("action") == "reorder"
	if orderForm && !reorder {
		v.NewOrder = typedOrder(r)
	}
	shown := true // msg, and not that the page couldn't be read
	fail := func(what string, err error) {
		log.Printf("❌ Purchasing %s: %v", what, err)
		v.Error, v.ErrorOrderID, v.ErrorOrder = "Purchasing is unavailable right now. Please try again.", 0, ""
		shown = false
		status = http.StatusInternalServerError
	}
	suggestions, err := repository.ReorderSuggestions(ctx, h.Pool, ws)
	if err != nil {
		fail("reorder list", err)
		v.ReorderUnavailable = true
		suggestions = nil
	}
	for _, s := range suggestions {
		v.Reorder = append(v.Reorder, render.ReorderRow{ProductID: s.ProductID, Name: s.Name, SKU: s.SKU, Stock: s.Stock,
			Level: s.Level, OnOrder: s.OnOrder, Units: s.Units, UnitCost: plainCents(s.UnitCostCents)})
	}
	if v.NotCounted, err = repository.NotCountedProducts(ctx, h.Pool, ws); err != nil {
		fail("products not counted", err)
	}
	orders, err := repository.ListPurchaseOrders(ctx, h.Pool, ws, 0, 50)
	if err != nil {
		fail("orders", err)
		v.OrdersUnavailable = true
		orders = nil
	}
	for _, o := range orders {
		v.Orders = append(v.Orders, render.PurchaseOrderRow{ID: o.ID, Label: o.Label(), Supplier: o.SupplierName,
			Status: poStatusLabel[o.Status], StatusClass: o.Status, Total: signedAmount(cur, o.OrderedCents()),
			Outstanding: o.OutstandingUnits(), Created: o.CreatedAt.In(loc).Format("Jan 2, 2006")})
	}
	suppliers, err := repository.ListSuppliers(ctx, h.Pool, ws, false)
	if err != nil {
		fail("suppliers", err)
		v.SuppliersUnavailable = true
		suppliers = nil
	}
	// Every supplier can be ordered from; the Suppliers section shows the
	// first few, so only theirs need a balance.
	var listed []int64
	for _, s := range suppliers[:min(len(suppliers), overviewSuppliers)] {
		listed = append(listed, s.ID)
	}
	balances, err := repository.SupplierBalancesFor(ctx, h.Pool, ws, listed)
	if err != nil {
		fail("supplier balances", err)
		v.BalancesUnavailable = true
		balances = nil
	}
	for _, s := range suppliers {
		b := balances[s.ID]
		v.Suppliers = append(v.Suppliers, render.SupplierRow{ID: s.ID, Name: s.Name, Terms: s.Terms,
			OnOrder: signedAmount(cur, b.OnOrderCents), Unbilled: signedAmount(cur, b.UnbilledReceivedCents),
			Owed: signedAmount(cur, b.OwedCents), OwesSomething: b.OwedCents > 0})
	}
	products, err := repository.PurchasableProducts(ctx, h.Pool, ws)
	if err != nil {
		fail("products", err)
	}
	if len(products) >= repository.PurchasableLimit {
		n, err := repository.PurchasableCount(ctx, h.Pool, ws)
		if err != nil {
			fail("products", err)
			// Not known to be more than are listed: the form stays as it was sent.
			_, chosen := r.PostForm["product"]
			v.TypeProducts = !chosen
		}
		v.ProductsInAll = n
	}
	keep := listedFormLines
	if v.TypeProducts || v.ProductsInAll > len(products) {
		keep = typedFormLines
	}
	var sent int
	if v.NewOrder.Lines, sent = keptLines(v.NewOrder.Lines, keep); sent > keep && len(products) > 0 && len(v.Suppliers) > 0 {
		v.Error += fmt.Sprintf(" You sent %d lines, and this form can hold %d. The lines after the first %d are not on it: saving it orders only the lines shown.", sent, keep, keep)
	}
	for _, p := range products {
		v.Products = append(v.Products, render.PurchaseProductOption{ID: p.ID, Typed: buyLabel(domain.Product{Name: p.Name, SKU: p.SKU}),
			Label: fmt.Sprintf("%s (%s) · %d on hand", p.Name, p.SKU, p.Stock), UnitCost: plainCents(p.CostCents)})
	}
	// The last thing decided, with the page's message: the form that was sent
	// keeps its key. The other form never gets it.
	if key := r.PostFormValue("token"); orderForm && strings.TrimSpace(key) != "" && !(msg.newKey && shown) {
		if reorder {
			v.ReorderToken = key
		} else {
			v.Token = key
		}
	}
	h.render(w, r, status, "Purchasing", v)
}

func (h *PurchasingHandler) createSupplier(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	in, ok := supplierInput(r)
	if !ok {
		h.overview(w, r, http.StatusBadRequest, "Enter the supplier's lead time as a whole number of days, or leave it blank.")
		return
	}
	s, err := repository.CreateSupplier(r.Context(), h.Pool, workspaceID(r), in, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case supplierMessage(err) != "":
		status := http.StatusBadRequest
		if errors.Is(err, repository.ErrSupplierExists) {
			status = http.StatusConflict
		}
		h.overview(w, r, status, supplierMessage(err))
	case err != nil:
		log.Println("❌ Purchasing supplier:", err)
		h.overview(w, r, http.StatusInternalServerError, "The supplier could not be saved. Please try again.")
	default:
		supplierRedirect(w, r, s.ID, "added")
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
	case r.PostFormValue("back") == "page":
		supplierRedirect(w, r, id, "archived")
	default:
		http.Redirect(w, r, PurchasingPath+"?done=archived", http.StatusSeeOther)
	}
}

// orderFormLines is how many empty rows the new order form has. A refused
// one comes back with up to typedFormLines, the most an order can have, where
// products are typed, and up to listedFormLines where each row carries the
// whole list of products to choose from.
const (
	orderFormLines  = 5
	listedFormLines = 20
	typedFormLines  = 200
)

// keptLines is the rows the form shows, at most keep, and how many were sent
// with something in them. Empty rows go first when there are too many.
func keptLines(lines []render.PurchaseOrderFormLine, keep int) ([]render.PurchaseOrderFormLine, int) {
	if len(lines) <= keep {
		return lines, len(lines)
	}
	used := slices.DeleteFunc(lines, unusedLine)
	sent := len(used)
	for len(used) < orderFormLines {
		used = append(used, render.PurchaseOrderFormLine{})
	}
	return used[:min(len(used), keep)], sent
}

// unusedLine reports a row with nothing chosen or typed in it.
func unusedLine(l render.PurchaseOrderFormLine) bool {
	return strings.TrimSpace(l.Product+l.Item+l.Units+l.CaseUnits+l.Cost) == ""
}

// formLineNumber is which line of the form row i is when the form comes back
// with at most keep rows, where keptLines leaves the empty ones out.
func formLineNumber(lines []render.PurchaseOrderFormLine, i, keep int) int {
	n := i + 1
	if len(lines) > keep {
		for _, l := range lines[:i] {
			if unusedLine(l) {
				n--
			}
		}
	}
	return n
}

// typedOrder is the new order form as it was sent, so a refusal never costs
// the owner what was typed. keptLines then limits its rows.
func typedOrder(r *http.Request) render.PurchaseOrderForm {
	f := render.PurchaseOrderForm{Open: true, Supplier: r.PostFormValue("supplier"), Note: r.PostFormValue("note")}
	at := func(name string, i int) string {
		if vs := r.PostForm[name]; i < len(vs) {
			return vs[i]
		}
		return ""
	}
	// A large catalog's products are typed as item, not chosen as product (#1395).
	n := orderFormLines
	for _, name := range []string{"product", "item", "units", "caseUnits", "cost"} {
		n = max(n, len(r.PostForm[name]))
	}
	for i := range n {
		f.Lines = append(f.Lines, render.PurchaseOrderFormLine{Product: at("product", i), Item: at("item", i), Units: at("units", i), CaseUnits: at("caseUnits", i), Cost: at("cost", i)})
	}
	return f
}

// createOrder saves a draft: from ticked reorder rows (action=reorder) or
// from typed lines (product, units, units in a case and cost, in matching
// order).
func (h *PurchasingHandler) createOrder(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	ctx, ws := r.Context(), workspaceID(r)
	key, shared := newOrderKey(r), ""
	if r.PostFormValue("action") == "reorder" {
		key, shared = reorderKey(r)
	}
	unchecked := func(err error) {
		log.Println("❌ Purchasing find order:", err)
		h.overview(w, r, http.StatusInternalServerError, "The order could not be checked. Look under Purchase orders before you enter it again.")
	}
	// A form that already made its order goes to it, whatever it says now.
	if id, err := repository.PurchaseOrderByKey(ctx, h.Pool, ws, key); err == nil {
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=created", PurchasingPath, id), http.StatusSeeOther)
		return
	} else if !errors.Is(err, repository.ErrNotFound) {
		unchecked(err)
		return
	}
	// An order under a key both forms of an old page had may be this reorder,
	// saved before the reorder list had its own keys, or that page's new
	// order. Nothing stored says which, so the owner does.
	if shared != "" {
		id, err := repository.PurchaseOrderByKey(ctx, h.Pool, ws, shared)
		if err == nil {
			made, err := repository.GetPurchaseOrder(ctx, h.Pool, ws, id)
			if err != nil { // also when not found: the key has an order
				unchecked(err)
				return
			}
			// With a new key, so that sending the form again saves.
			h.overviewFor(w, r, http.StatusConflict, overviewMessage{about: made, newKey: true, text: fmt.Sprintf("%s was already saved from this page, so nothing was saved now. If it is this reorder, nothing more is needed. If it is not, check which products are ticked and make the draft order again.", made.Label())})
			return
		}
		if !errors.Is(err, repository.ErrNotFound) {
			unchecked(err)
			return
		}
	}
	supplierID, _ := strconv.ParseInt(r.PostFormValue("supplier"), 10, 64)
	if supplierID <= 0 {
		h.overview(w, r, http.StatusBadRequest, "Choose the supplier for this order.")
		return
	}
	var o repository.PurchaseOrder
	var err error
	var onForm []int // each line's number on the form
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
		rows := typedOrder(r).Lines
		// A catalog too large to list has its products typed (#1395).
		_, typed := r.PostForm["item"]
		keep := listedFormLines
		if typed {
			keep = typedFormLines
		}
		var lines []repository.POLineInput
		for i, row := range rows {
			if unusedLine(row) {
				continue
			}
			ps := row.Product
			if typed {
				ps = row.Item
			}
			if strings.TrimSpace(ps) == "" {
				h.overview(w, r, http.StatusBadRequest, fmt.Sprintf(lineProductMessage, formLineNumber(rows, i, keep)))
				return
			}
			pid, err1 := strconv.Atoi(ps)
			if typed {
				var why string
				if pid, why, err1 = h.namedProduct(r, ps); why != "" {
					h.overview(w, r, http.StatusBadRequest, why)
					return
				}
				if err1 != nil {
					log.Println("❌ Purchasing find product:", err1)
					h.overview(w, r, http.StatusInternalServerError, "The order could not be saved. Please try again.")
					return
				}
			}
			n, err2 := strconv.Atoi(strings.TrimSpace(row.Units))
			c, typedErr := typedMoney(r, row.Cost)
			if typedErr != nil {
				h.overview(w, r, http.StatusBadRequest, typedErr.Error())
				return
			}
			cents, okCost := poParseCents(c)
			if err1 != nil || err2 != nil || n <= 0 || !okCost {
				h.overview(w, r, http.StatusBadRequest, "For each product, enter whole units above zero and a unit cost such as 3.00.")
				return
			}
			size, okSize := parseCase(row.CaseUnits)
			if !okSize {
				h.overview(w, r, http.StatusBadRequest, fmt.Sprintf(caseSizeMessage, "each product"))
				return
			}
			if size > 1 && tooManyUnits(n, size) {
				h.overview(w, r, http.StatusBadRequest, fmt.Sprintf(caseTotalMessage, "a product"))
				return
			}
			if slices.ContainsFunc(lines, func(l repository.POLineInput) bool { return l.ProductID == pid && l.PackUnits != size }) {
				h.overview(w, r, http.StatusBadRequest, fmt.Sprintf(caseTwiceMessage, "A product", "order", "order", ""))
				return
			}
			lines = append(lines, repository.POLineInput{ProductID: pid, Units: n, UnitCostCents: cents, PackUnits: size})
			onForm = append(onForm, formLineNumber(rows, i, keep))
		}
		if len(lines) == 0 {
			h.overview(w, r, http.StatusBadRequest, "Add at least one product to the order.")
			return
		}
		if len(lines) > typedFormLines {
			h.overview(w, r, http.StatusBadRequest, fmt.Sprintf("An order can have at most %d lines, so this one was not saved.", typedFormLines))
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
		msg := "One of those products is not an active product in your catalog."
		var at *repository.POLineError
		if errors.As(err, &at) && at.Line < len(onForm) {
			msg = fmt.Sprintf(lineInactiveMessage, onForm[at.Line]) + " Choose another, or clear the line."
		}
		h.overview(w, r, http.StatusBadRequest, msg)
	case errors.Is(err, repository.ErrSupplierArchived), errors.Is(err, repository.ErrNotFound):
		h.overview(w, r, http.StatusBadRequest, "Choose one of your current suppliers.")
	case errors.Is(err, repository.ErrPOText):
		h.overview(w, r, http.StatusBadRequest, "The note is too long. Keep it under 500 characters.")
	case errors.Is(err, repository.ErrPOKey):
		msg := "This form expired, so the order was not saved. It is still on the form: check it and save it again."
		if r.PostFormValue("action") == "reorder" {
			msg = "This form expired, so the order was not saved. Check which products are ticked and make it again."
		}
		// The key it was sent with never saves, so the form gets a new one.
		h.overviewFor(w, r, http.StatusBadRequest, overviewMessage{text: msg, newKey: true})
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
	case err != nil:
		log.Println("❌ Purchasing create order:", err)
		h.overview(w, r, http.StatusInternalServerError, "The order could not be saved. Please try again.")
	default:
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=created", PurchasingPath, o.ID), http.StatusSeeOther)
	}
}

// order shows one order. entered carries typed delivery units back after
// an error.
func (h *PurchasingHandler) order(w http.ResponseWriter, r *http.Request, id int64, status int, errMsg string, entered map[int64]string) {
	cur := businessCurrency(r)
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
	acct, _ := AccountFrom(ctx)
	manage := acct.CanManageTeam() // an accountant is offered no step
	if err == nil && len(bills) > 0 && manage {
		accounts, err = repository.PayAccounts(ctx, h.Pool, ws)
	}
	if err != nil {
		log.Println("❌ Purchasing order:", err)
		http.Error(w, "This order is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	d := &render.PurchaseOrderDetail{ID: o.ID, Label: o.Label(), Supplier: o.SupplierName, Status: poStatusLabel[o.Status],
		StatusClass: o.Status, Note: o.Note, Created: o.CreatedAt.In(loc).Format("Mon, Jan 2, 2006"),
		Total: signedAmount(cur, o.OrderedCents()), Outstanding: o.OutstandingUnits(),
		Received: signedAmount(cur, rec.ReceivedCents), Billed: signedAmount(cur, rec.BilledCents), Unbilled: signedAmount(cur, rec.UnbilledCents),
		BilledAhead: rec.UnbilledCents < 0}
	switch {
	case !manage:
	case o.Status == repository.POStatusDraft:
		d.CanApprove, d.CanCancel = true, true
	case o.Status == repository.POStatusApproved:
		d.CanSend, d.CanCancel, d.CanReceive = true, true, true
	case o.Status == repository.POStatusSent, o.Status == repository.POStatusPartlyReceived:
		d.CanCancel, d.CanReceive = true, true
	}
	d.CanReceive = d.CanReceive && o.OutstandingUnits() > 0
	d.CanBill = manage && o.Status != repository.POStatusDraft && !(o.Status == repository.POStatusCancelled && rec.ReceivedCents == 0)
	if rec.UnbilledCents > 0 {
		d.SuggestedBill = plainCents(rec.UnbilledCents)
	}
	for _, l := range o.Lines {
		row := render.PurchaseLineRow{LineID: l.ID, Name: l.Name, SKU: l.SKU, Ordered: l.OrderedUnits,
			Received: l.ReceivedUnits, Cancelled: l.CancelledUnits, Outstanding: l.Outstanding(),
			UnitCost: signedAmount(cur, l.UnitCostCents), Entered: entered[l.ID]}
		if l.ByCase() {
			row.CaseOf, row.StockUnits = l.PackUnits, l.StockOrdered()
		}
		d.Lines = append(d.Lines, row)
	}
	for _, b := range bills {
		row := render.PurchaseBillRow{ID: b.ID, InvoiceRef: b.InvoiceRef, BilledOn: b.BilledOn.Format("Jan 2, 2006"),
			Amount: signedAmount(cur, b.Cents), Paid: signedAmount(cur, b.PaidCents+b.CreditCents), Owed: signedAmount(cur, b.OwedCents),
			OwedValue: plainCents(b.OwedCents), Open: b.OwedCents > 0}
		if b.TaxCents != nil {
			row.Tax = businessTax(r).Label() + " " + signedAmount(cur, *b.TaxCents) + map[string]string{
				domain.PurchaseTaxRecoverable: ", claimed back", domain.PurchaseTaxInCost: ", part of the cost"}[b.TaxTreatment]
		}
		if b.AheadCents > 0 {
			row.Ahead = signedAmount(cur, b.AheadCents)
		}
		d.Bills = append(d.Bills, row)
	}
	for _, a := range accounts {
		d.PayAccounts = append(d.PayAccounts, render.PayAccountOption{ID: a.ID, Name: a.Name})
	}
	h.billTax(r, d, rec)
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
			h.order(w, r, id, http.StatusBadRequest, "Enter the "+h.lineWord(r, id, lineID)+" that arrived as whole numbers. Leave a line blank if none came.", entered)
			return
		}
		lines = append(lines, repository.POReceiveLine{LineID: lineID, Units: n})
	}
	if len(lines) == 0 {
		h.order(w, r, id, http.StatusBadRequest, "Enter how many "+h.lineWord(r, id, 0)+" arrived for at least one line.", entered)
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
	case errors.Is(err, repository.ErrStockNotTracked):
		h.order(w, r, id, http.StatusConflict, "A product on this delivery is now made to order, so its stock is not tracked and nothing was received. Clear that line, or untick Made to order on the product page first.", entered)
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
	typed, err := typedMoney(r, r.PostFormValue("amount"))
	if err != nil {
		h.order(w, r, id, http.StatusBadRequest, err.Error(), nil)
		return
	}
	cents, ok := poParseCents(typed)
	if !ok || cents <= 0 {
		h.order(w, r, id, http.StatusBadRequest, "Enter the bill's total, such as 30.00.", nil)
		return
	}
	var tax *int64
	if typed := strings.TrimSpace(r.PostFormValue("tax")); typed != "" {
		c, ok := poParseCents(typed)
		if !ok {
			h.order(w, r, id, http.StatusBadRequest, fmt.Sprintf("Enter the %s on the bill, such as 3.00, or leave it blank.", businessTax(r).Inline()), nil)
			return
		}
		tax = &c
	}
	b, err := repository.RecordSupplierBill(r.Context(), h.Pool, workspaceID(r), id, repository.POBillInput{
		Cents: cents, InvoiceRef: r.PostFormValue("invoice"), Key: poFormKey(r),
		AcceptAhead: r.PostFormValue("ahead") == "yes", AheadReason: r.PostFormValue("aheadReason"),
		On: h.today(r), TaxCents: tax, TaxTreatment: r.PostFormValue("treatment"),
	}, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrBillExceedsReceived):
		h.order(w, r, id, http.StatusConflict, "This bill is for more than has arrived on the order, so it wasn't recorded. Check the amount, or tick that the supplier billed before delivering and say why."+billTooHighHint(acct.Workspace), nil)
	case errors.Is(err, repository.ErrBillTax):
		h.order(w, r, id, http.StatusBadRequest, fmt.Sprintf("The %s can't be more than the bill's total.", businessTax(r).Inline()), nil)
	case errors.Is(err, repository.ErrBillTaxChanged):
		h.order(w, r, id, http.StatusConflict, fmt.Sprintf("How %s on purchases is treated changed in Business settings after this page opened, so the bill wasn't recorded. Check the form below and record it again.", businessTax(r).Inline()), nil)
	case errors.Is(err, repository.ErrBillTaxAccount):
		h.order(w, r, id, http.StatusConflict, "Your books can't take this tax: account 1205, Tax recoverable on purchases, is archived or used for something else. Ask your accountant, then record the bill again.", nil)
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
	typed, err := typedMoney(r, r.PostFormValue("amount"))
	if err != nil {
		h.order(w, r, id, http.StatusBadRequest, err.Error(), nil)
		return
	}
	cents, ok := poParseCents(typed)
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
	case errors.Is(err, repository.ErrBeforeBill):
		h.order(w, r, id, http.StatusConflict, "This bill is dated after today. You can pay it on or after the bill date.", nil)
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

// namedProduct is the active, stock-tracked product that typed text names,
// as Record a purchase finds it: "Name (SKU)" from the list, a SKU, a barcode or a whole
// name. why says what to do when it names none, or more than one.
func (h *PurchasingHandler) namedProduct(r *http.Request, text string) (id int, why string, err error) {
	ids, err := repository.StockedProductsNamed(r.Context(), h.Pool, workspaceID(r), text)
	switch {
	case err != nil:
		return 0, "", err
	case len(ids) > 1:
		return 0, fmt.Sprintf("More than one of your products is called “%s”. Pick it from the list, or type its SKU.", clip(strings.TrimSpace(text), 80)), nil
	case len(ids) == 0:
		return 0, fmt.Sprintf("“%s” is not an active product in your catalog. Pick it from the list, or type its SKU or barcode.", clip(strings.TrimSpace(text), 80)), nil
	}
	return ids[0], "", nil
}
