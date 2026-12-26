package handlers

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
	"aumkeeper/internal/shopifyorders"
)

// ImportedOrdersPath is where drafts and past orders from Shopify are.
const ImportedOrdersPath = "/draft-orders"

// ImportedOrdersHandler brings Shopify drafts and past orders in, and lets
// the owner review, edit, confirm or discard them (#1756). Owners and
// admins only.
type ImportedOrdersHandler struct {
	Renderer *render.Renderer
	Service  *services.ImportedOrderService // nil when no database is configured
}

func NewImportedOrdersHandler(r *render.Renderer, s *services.ImportedOrderService) *ImportedOrdersHandler {
	return &ImportedOrdersHandler{Renderer: r, Service: s}
}

func (h *ImportedOrdersHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if acct, ok := AccountFrom(r.Context()); !ok || !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can import orders.", http.StatusForbidden)
		return
	}
	if h.Service == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	reading := r.Method == http.MethodGet || r.Method == http.MethodHead
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, ImportedOrdersPath), "/")
	first, action, _ := strings.Cut(rest, "/")
	id, _ := strconv.Atoi(first)
	switch {
	case rest == "" && reading:
		h.list(w, r, http.StatusOK, render.ImportedOrdersView{Kind: importedKind(r.URL.Query().Get("kind"))})
	case (rest == "import" || rest == "import/commit") && r.Method == http.MethodPost:
		h.check(w, r, rest == "import/commit")
	case rest == "import" && reading:
		http.Redirect(w, r, ImportedOrdersPath, http.StatusSeeOther)
	case id > 0 && action == "" && reading:
		h.one(w, r, id, http.StatusOK, nil, nil)
	case id > 0 && action == "" && r.Method == http.MethodPost:
		h.edit(w, r, id)
	case id > 0 && action == "confirm" && r.Method == http.MethodPost:
		h.confirm(w, r, id)
	case id > 0 && action == "discard" && r.Method == http.MethodPost:
		h.discard(w, r, id)
	case rest == "" || rest == "import" || rest == "import/commit" || id > 0 && (action == "" || action == "confirm" || action == "discard"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func importedKind(v string) string {
	if v == domain.ImportedHistorical {
		return v
	}
	return domain.ImportedDraft
}

func (h *ImportedOrdersHandler) render(w http.ResponseWriter, r *http.Request, status int, page, title string, v render.ImportedOrdersView) {
	v.Past = v.Kind == domain.ImportedHistorical
	h.Renderer.RenderStatus(w, status, page, &render.RenderData{Title: title, Page: "orders", Account: accountFor(r), Imported: v})
}

func (h *ImportedOrdersHandler) list(w http.ResponseWriter, r *http.Request, status int, v render.ImportedOrdersView) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	orders, more, err := h.Service.List(r.Context(), workspaceID(r), v.Kind, page)
	if err != nil {
		log.Println("❌ list imported orders:", err)
		http.Error(w, "The imported orders could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	if more {
		v.Older = page + 1
	}
	v.Newer = page - 1
	cur := businessCurrency(r)
	for _, o := range orders {
		row := render.ImportedOrderRow{ID: o.ID, Number: o.Number, Customer: importedCustomer(o), Date: o.Date.Format("Jan 2, 2006"),
			Items: itemCounts(o.LineCount, o.Units), Total: cur.Cents(o.Total), Status: importedStatus(o), OrderID: o.OrderID}
		if o.OrderID != 0 {
			row.OrderCode = domain.Order{Number: o.OrderNumber}.Code()
		}
		if o.State == domain.ImportedKept && o.Kind == domain.ImportedDraft {
			var todo []string
			if o.CustomerID == 0 {
				todo = append(todo, "the customer")
			}
			if o.Unmatched > 0 {
				todo = append(todo, count(o.Unmatched, "product", "products"))
			}
			if len(todo) > 0 {
				row.Todo = "Still to choose: " + strings.Join(todo, " and ")
			}
		}
		v.Rows = append(v.Rows, row)
	}
	if v.Notice == "" {
		v.Notice = importedNotice(r.URL.Query())
	}
	title := "Draft orders"
	if v.Kind == domain.ImportedHistorical {
		title = "Past orders"
	}
	h.render(w, r, status, "imported_orders", title, v)
}

// importedNotice says what an import did, from the numbers in the address.
func importedNotice(q url.Values) string {
	if q.Get("done") == "discarded" {
		return "The order was discarded. Its number can be imported again."
	}
	if q.Get("done") != "imported" {
		return ""
	}
	n := func(k string) int {
		v, err := strconv.Atoi(q.Get(k))
		if err != nil || v < 0 || v > 100000 {
			return 0
		}
		return v
	}
	out := count(n("orders"), "order", "orders") + " imported."
	if v := n("already"); v > 0 {
		out += " " + count(v, "was", "were") + " there already."
	}
	if v := n("customers"); v > 0 {
		out += " " + count(v, "customer", "customers") + " added."
	}
	if v := n("products"); v > 0 {
		out += " " + count(v, "product", "products") + " added, with no stock."
	}
	if v := n("left"); v > 0 {
		out += " " + count(v, "product", "products") + " could not be added, because the code is in use. Choose them in the order."
	}
	if v := n("fix"); v > 0 {
		out += " Left out of the file: " + count(v, "order", "orders") + "."
	}
	return out + " Stock, sales and your books have not changed."
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func itemCounts(lines, units int) string {
	return count(lines, "product line", "product lines") + ", " + count(units, "item", "items")
}

func importedCustomer(o domain.ImportedOrder) string {
	switch {
	case o.Customer != "":
		return o.Customer
	case o.Company != "":
		return o.Company
	case o.Name != "":
		return o.Name
	case o.Email != "":
		return o.Email
	}
	return "No customer"
}

func importedStatus(o domain.ImportedOrder) string {
	if o.State == domain.ImportedConfirmed {
		return "Confirmed"
	}
	return shopifyStatus(o.SourceStatus, o.PaymentStatus, o.FulfillmentStatus, o.Kind)
}

func shopifyStatus(status, payment, fulfillment, kind string) string {
	var out []string
	switch status {
	case shopifyorders.StatusInvoiceSent:
		out = append(out, "Invoice sent")
	case shopifyorders.StatusCompleted:
		out = append(out, "Completed")
	case shopifyorders.StatusOpen:
		out = append(out, "Open draft")
	default:
		if kind == domain.ImportedDraft {
			out = append(out, "Draft")
		}
	}
	if kind == domain.ImportedHistorical {
		for _, v := range []string{payment, fulfillment} {
			if v = strings.ReplaceAll(v, "_", " "); v != "" {
				out = append(out, strings.ToUpper(v[:1])+v[1:])
			}
		}
	}
	return strings.Join(out, ", ")
}

// check reads a file and shows what importing it would do, or imports it.
func (h *ImportedOrdersHandler) check(w http.ResponseWriter, r *http.Request, commit bool) {
	v := render.ImportedOrdersView{Kind: domain.ImportedDraft}
	// The page sends the file's orders back as text, which grows when a
	// form encodes it.
	r.Body = http.MaxBytesReader(w, r.Body, 3*services.MaxShopifyBytes)
	var err error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err = r.ParseMultipartForm(services.MaxShopifyBytes); err == nil {
			defer r.MultipartForm.RemoveAll()
		}
	} else {
		err = r.ParseForm()
	}
	if err != nil {
		v.Problem = "The file could not be read, or it is too large. Export fewer orders from Shopify at once."
		h.list(w, r, http.StatusBadRequest, v)
		return
	}
	v.Kind = importedKind(r.PostFormValue("kind"))
	src := []byte(r.PostFormValue("list"))
	if r.MultipartForm != nil {
		if f, _, err := r.FormFile("file"); err == nil {
			pasted := len(strings.TrimSpace(string(src))) > 0
			src, err = io.ReadAll(io.LimitReader(f, services.MaxShopifyBytes+1))
			f.Close()
			if err != nil {
				v.Problem = "The file could not be read. Choose it again."
				h.list(w, r, http.StatusBadRequest, v)
				return
			}
			if pasted && len(src) > 0 {
				v.Problem = "You chose a file and pasted rows too. Send one at a time."
				h.list(w, r, http.StatusUnprocessableEntity, v)
				return
			}
		}
	}
	if len(strings.TrimSpace(string(src))) == 0 {
		v.Problem = "Choose the file you exported from Shopify, or paste its rows."
		h.list(w, r, http.StatusUnprocessableEntity, v)
		return
	}
	left := unreadOrders(r.PostFormValue("left_out"))
	choose := services.ImportChoices{Pick: map[string]string{}, Typed: map[string]string{}, AllProducts: r.PostFormValue("all_products")}
	for name, vals := range r.PostForm {
		if k, ok := strings.CutPrefix(name, "pick_"); ok && len(vals) > 0 {
			choose.Pick[k] = vals[0]
		} else if k, ok := strings.CutPrefix(name, "find_"); ok && len(vals) > 0 {
			choose.Typed[k] = vals[0]
		}
	}

	cur := businessCurrency(r)
	var plan services.ImportedPlan
	if commit {
		var res services.ImportedResult
		plan, res, err = h.Service.Import(r.Context(), workspaceID(r), v.Kind, src, cur, choose, actor(r))
		if err == nil && !plan.Problem && plan.Add > 0 {
			log.Printf("✅ imported %d %s orders, %d already there, %d customers and %d products added", res.Orders, v.Kind, res.Already, res.Customers, res.Products)
			q := url.Values{"kind": {v.Kind}, "done": {"imported"}}
			for k, n := range map[string]int{"orders": res.Orders, "already": res.Already, "customers": res.Customers, "products": res.Products, "left": res.ProductsLeft, "fix": plan.Fix + len(left)} {
				if n > 0 || k == "orders" {
					q.Set(k, strconv.Itoa(n))
				}
			}
			http.Redirect(w, r, ImportedOrdersPath+"?"+q.Encode(), http.StatusSeeOther)
			return
		}
	} else {
		plan, err = h.Service.Plan(r.Context(), workspaceID(r), v.Kind, src, cur, choose)
	}
	if errors.Is(err, services.ErrList) {
		v.Problem = err.Error()
		h.list(w, r, http.StatusUnprocessableEntity, v)
		return
	}
	if err != nil {
		log.Printf("❌ import orders: workspace %d: %v", workspaceID(r), err)
		v.Problem = "Something went wrong and no order was imported. Products chosen to be added may be in your products already; they won't be added twice. Please choose the file again."
		h.list(w, r, http.StatusInternalServerError, v)
		return
	}
	status := http.StatusOK
	if plan.Problem {
		v.Problem = "Look at the answers marked below, then check again."
		status = http.StatusUnprocessableEntity
	}
	fillCheck(&v, plan, cur, left)
	h.render(w, r, status, "imported_orders", "Check the orders", v)
}

// unreadOrders reads the orders of the file that could not be read. The page sends
// them along, so they stay in sight until the import is done.
func unreadOrders(s string) []render.ImportedCheckRow {
	var out []render.ImportedCheckRow
	b, err := base64.StdEncoding.DecodeString(s)
	if s == "" || err != nil || json.Unmarshal(b, &out) != nil || len(out) > shopifyorders.MaxOrders {
		return nil
	}
	for i, o := range out {
		out[i] = render.ImportedCheckRow{Line: o.Line, Number: o.Number, Label: "Left out", Customer: o.Customer, Date: o.Date, Items: o.Items, Total: o.Total, Reasons: o.Reasons}
	}
	return out
}

func fillCheck(v *render.ImportedOrdersView, plan services.ImportedPlan, cur currency.Currency, left []render.ImportedCheckRow) {
	v.Checking, v.Add, v.Skip, v.Fix, v.Lines = true, plan.Add, plan.Skip, plan.Fix, plan.Lines
	v.List, v.NewCustomers, v.NewProducts, v.AllProducts = plan.Text, plan.NewCustomers, plan.NewProducts, plan.AllProducts
	v.Ignored, v.Removed = plan.Ignored, plan.Removed
	carried := len(left)
	label := map[string]string{services.ListAdd: "Will import", services.ListSkip: "Skipped", services.ListFix: "Left out"}
	for _, p := range plan.Rows {
		o := p.Order
		row := render.ImportedCheckRow{Line: o.Line, Number: o.Number, Label: label[p.Outcome], Customer: p.Customer, CustomerBy: p.MatchBy,
			Items: itemCounts(len(o.Lines), o.Units()), Status: shopifyStatus(o.Status, o.Payment, o.Fulfillment, v.Kind), Total: cur.Cents(p.Money.Total),
			Reasons: p.Reasons, Notes: p.Notes, ExistingID: p.ExistingID}
		if !o.Date.IsZero() {
			row.Date = o.Date.Format("Jan 2, 2006")
		}
		if p.NewCustomer {
			row.CustomerBy = "new"
		}
		if p.Outcome == services.ListAdd {
			row.Matched = fmt.Sprintf("%d of %d product lines matched", p.Matched, len(o.Lines))
			for i, l := range o.Lines {
				d := fmt.Sprintf("%d × %s = %s", l.Quantity, cur.Cents(l.Unit), cur.Cents(l.Total()))
				if l.Discount > 0 {
					d += " after " + cur.Cents(l.Discount) + " off"
				}
				row.Products = append(row.Products, render.ImportedCheckLine{Name: l.Name, Detail: d, Match: p.Products[i]})
			}
		}
		v.Check = append(v.Check, row)
		if len(o.Problems) > 0 {
			left = append(left, row) // not in the text sent back
		}
	}
	v.Fix, v.Check = plan.Fix+carried, append(v.Check, left[:carried]...)
	if len(left) > 0 {
		b, _ := json.Marshal(left)
		v.LeftOut = base64.StdEncoding.EncodeToString(b)
	}
	missing := func(list []services.Missing) (out []render.ImportedMissing) {
		for _, m := range list {
			x := render.ImportedMissing{Key: m.Key, Label: m.Label, Detail: m.Detail, Pick: m.Pick, Typed: m.Typed, Problem: m.Problem}
			if m.Orders > 1 {
				x.Detail = strings.TrimPrefix(x.Detail+" · on "+strconv.Itoa(m.Orders)+" orders", " · ")
			}
			listed := false
			for _, s := range m.Like {
				val := "id:" + strconv.Itoa(s.ID)
				listed = listed || val == m.Pick
				x.Like = append(x.Like, render.ImportedOption{Value: val, Label: s.Label})
			}
			if strings.HasPrefix(m.Pick, "id:") && !listed {
				x.Like = append(x.Like, render.ImportedOption{Value: m.Pick, Label: "The one you typed"})
			}
			out = append(out, x)
		}
		return out
	}
	v.Customers, v.Products = missing(plan.Customers), missing(plan.Products)
}

// newLines is how many empty lines the edit form has.
const newLines = 2

// one shows an imported order. typed and problem are what could not be saved.
func (h *ImportedOrdersHandler) one(w http.ResponseWriter, r *http.Request, id, status int, typed *services.ImportedEdit, problem error) {
	o, err := h.Service.Get(r.Context(), workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ imported order:", err)
		http.Error(w, "The order could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	cur := businessCurrency(r)
	v := render.ImportedOrdersView{Kind: o.Kind}
	d := &v.Order
	*d = render.ImportedOrderDetail{ID: o.ID, Version: o.Version, Number: o.Number, State: o.State, Open: o.State == domain.ImportedKept,
		Status: shopifyStatus(o.SourceStatus, o.PaymentStatus, o.FulfillmentStatus, o.Kind), InvoiceSent: o.InvoiceSent,
		Customer: o.Customer, Date: o.Date.Format("2006-01-02"), DateLabel: o.Date.Format("January 2, 2006"), Notes: o.Notes,
		Items: itemCounts(o.LineCount, o.Units), Discount: plainOrBlank(o.Discount), Shipping: plainOrBlank(o.Shipping), Tax: plainOrBlank(o.Tax),
		Subtotal: cur.Cents(o.Subtotal()), Total: cur.Cents(o.Total), Today: h.Service.Today(r.Context()).Format("2006-01-02"), OrderID: o.OrderID}
	d.FileName = strings.TrimPrefix(strings.TrimSuffix(o.Name+", "+o.Company, ", "), ", ")
	d.Contact = strings.TrimPrefix(strings.TrimSuffix(o.Email+" · "+o.Phone, " · "), " · ")
	if o.TaxInclusive {
		d.TaxNote = "Already inside the prices."
	}
	if t := o.Original.Total; t != nil && *t != o.Total {
		d.Imported = cur.Cents(*t)
	}
	if o.OrderID != 0 {
		d.OrderCode = domain.Order{Number: o.OrderNumber}.Code()
	}
	if o.ClosedAt != nil {
		d.Closed = o.ClosedAt.Format("Jan 2, 2006")
	}
	if d.Open && o.Kind == domain.ImportedDraft {
		d.Todo = services.ToConfirm(o, cur)
	}
	uncounted := map[int]int{}
	for _, l := range o.Lines {
		if l.NotCounted {
			uncounted[l.ProductID] += l.Quantity
		}
	}
	if len(uncounted) > 0 {
		n := 0
		for _, q := range uncounted {
			n += q
		}
		d.Uncounted = count(len(uncounted), "product here has", "products here have") + " never been counted. Confirming records " + count(n, "item", "items") + " as their starting stock and takes them out again, so they end at 0."
	}
	for i, l := range o.Lines {
		d.Lines = append(d.Lines, render.ImportedDetailLine{Index: i, Name: l.Name, SKU: l.SKU, Product: l.Product, Quantity: strconv.Itoa(l.Quantity),
			Price: shopifyorders.Plain(l.Unit), Discount: plainOrBlank(l.Discount), Total: cur.Cents(l.Total())})
	}
	if d.Open {
		for range newLines {
			d.Lines = append(d.Lines, render.ImportedDetailLine{Index: -1})
		}
	}
	if problem != nil {
		v.Problem = problem.Error()
		var field *services.FieldError
		if errors.As(problem, &field) {
			d.Edited.Problems = map[string]string{field.Field: field.Msg}
		}
	}
	if typed != nil {
		d.Date, d.Notes, d.Discount, d.Shipping, d.Tax = typed.Date, typed.Notes, typed.Discount, typed.Shipping, typed.Tax
		d.Edited.Customer, d.Edited.AddCustomer = typed.Customer, typed.AddCustomer
		if len(typed.Lines) == len(d.Lines) {
			for i, l := range typed.Lines {
				t := &d.Lines[i]
				if t.Index == l.Index {
					t.Typed, t.Quantity, t.Price, t.Discount = l.Product, l.Quantity, l.Price, l.Discount
					t.Problem = d.Edited.Problems[fmt.Sprintf("line%d", i)]
				}
			}
		}
	}
	switch q := r.URL.Query().Get("done"); {
	case problem != nil:
	case q == "saved":
		v.Notice = "Saved. Stock, sales and your books have not changed."
		if r.URL.Query().Get("removed") == "1" {
			v.Notice += " We took a number that looked like a Social Security or card number out of the notes."
		}
	case q == "confirmed" && o.State == domain.ImportedConfirmed:
		v.Notice = "Confirmed as " + d.OrderCode + ". Its items were taken out of stock."
	}
	title := "Draft " + o.Number
	if o.Kind == domain.ImportedHistorical {
		title = "Past order " + o.Number
	}
	h.render(w, r, status, "imported_order", title, v)
}

func plainOrBlank(c int64) string {
	if c == 0 {
		return ""
	}
	return shopifyorders.Plain(c)
}

func (h *ImportedOrdersHandler) edit(w http.ResponseWriter, r *http.Request, id int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form could not be read. Go back and try again.", http.StatusBadRequest)
		return
	}
	in := services.ImportedEdit{Date: r.PostFormValue("date"), Notes: r.PostFormValue("notes"), Customer: r.PostFormValue("customer"),
		AddCustomer: r.PostFormValue("add_customer") == "1", Discount: r.PostFormValue("discount"), Shipping: r.PostFormValue("shipping"), Tax: r.PostFormValue("tax")}
	in.Version, _ = strconv.Atoi(r.PostFormValue("version"))
	f := r.PostForm
	index := f["index"]
	for _, name := range []string{"product", "quantity", "price", "line_discount"} {
		if len(f[name]) != len(index) {
			h.one(w, r, id, http.StatusBadRequest, nil, &services.FieldError{Field: "form", Msg: "Part of the form was missing, so nothing was saved. Try again."})
			return
		}
	}
	for i := range index {
		n, err := strconv.Atoi(index[i])
		if err != nil {
			n = -1
		}
		in.Lines = append(in.Lines, services.ImportedEditLine{Index: n, Product: f["product"][i], Quantity: f["quantity"][i], Price: f["price"][i], Discount: f["line_discount"][i]})
	}
	removed, err := h.Service.Edit(r.Context(), workspaceID(r), id, in)
	next := fmt.Sprintf("%s/%d?done=saved", ImportedOrdersPath, id)
	if removed {
		next += "&removed=1"
	}
	h.after(w, r, id, err, &in, next)
}

func (h *ImportedOrdersHandler) confirm(w http.ResponseWriter, r *http.Request, id int) {
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	_, err := h.Service.Confirm(r.Context(), workspaceID(r), id, version, r.PostFormValue("day"), actor(r))
	h.after(w, r, id, err, nil, fmt.Sprintf("%s/%d?done=confirmed", ImportedOrdersPath, id))
}

func (h *ImportedOrdersHandler) discard(w http.ResponseWriter, r *http.Request, id int) {
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	err := h.Service.Discard(r.Context(), workspaceID(r), id, version, actor(r))
	h.after(w, r, id, err, nil, ImportedOrdersPath+"?done=discarded&kind="+importedKind(r.PostFormValue("kind")))
}

// after goes on to next, or shows the order again with what went wrong.
func (h *ImportedOrdersHandler) after(w http.ResponseWriter, r *http.Request, id int, err error, typed *services.ImportedEdit, next string) {
	var field *services.FieldError
	switch {
	case err == nil:
		http.Redirect(w, r, next, http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.As(err, &field):
		h.one(w, r, id, http.StatusUnprocessableEntity, typed, field)
	case errors.Is(err, repository.ErrImportedClosed):
		h.one(w, r, id, http.StatusConflict, nil, &services.FieldError{Field: "form", Msg: "This order was already confirmed or discarded. Nothing was changed."})
	case errors.Is(err, repository.ErrEditConflict):
		h.one(w, r, id, http.StatusConflict, nil, &services.FieldError{Field: "form", Msg: "This order was changed since you opened it. Nothing was saved. Check it and try again."})
	case errors.Is(err, repository.ErrImportedIncomplete):
		h.one(w, r, id, http.StatusUnprocessableEntity, nil, &services.FieldError{Field: "form", Msg: "This draft isn't ready to confirm. See what is left below."})
	default:
		log.Printf("❌ imported order %d: %v", id, err)
		h.one(w, r, id, http.StatusInternalServerError, typed, &services.FieldError{Field: "form", Msg: "Something went wrong and nothing was saved. Please try again."})
	}
}
